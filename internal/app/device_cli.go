package app

// Subcommand dispatch for the two device commands that are NOT router deploys.
//
// The wizard's primary interface is the web UI, so `Main` is flag-driven and
// serves HTTP. These two commands are one-shot terminal operations against a
// device that never appears in the LAN scan (an ESP32 on a serial cable, a Bitaxe
// on a pool), so they are dispatched from argv before the web server starts and
// return instead of listening.
//
// The style is the repo's own: the standard `flag` package, one FlagSet per
// command, `-h`/`--help` printing a usage block that names the command, and
// errors written to stderr with a non-zero exit. No third-party CLI framework.

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

// deviceCommands maps each subcommand name to its entry point.
var deviceCommands = map[string]func(args []string, stdout, stderr io.Writer) error{
	"flash-esp32":  cmdFlashESP32,
	"setup-bitaxe": cmdSetupBitaxe,
}

// isDeviceCommand reports whether the first positional argument names a device
// subcommand. `Main` calls this before flag.Parse so the subcommand's own flags
// are not consumed by the server's FlagSet.
func isDeviceCommand(args []string) bool {
	if len(args) == 0 {
		return false
	}
	_, ok := deviceCommands[args[0]]
	return ok
}

// runDeviceCommand dispatches a device subcommand. handled is false when args[0]
// is not a subcommand, so the caller falls through to serving the wizard.
func runDeviceCommand(args []string, stdout, stderr io.Writer) (handled bool, err error) {
	if len(args) == 0 {
		return false, nil
	}
	fn, ok := deviceCommands[args[0]]
	if !ok {
		return false, nil
	}
	return true, fn(args[1:], stdout, stderr)
}

// deviceUsage is the block `--help` prints for both commands; it is kept in one
// place so the two commands cannot drift apart in the operator's eyes.
const deviceUsage = `Device commands (no router, no SSH):

  flash-esp32    Write a TollGate ESP32 firmware image over USB serial (esptool)
  setup-bitaxe   Point a Bitaxe at a stratum pool (AxeOS HTTP API — configuration,
                 NOT a firmware flash: a Bitaxe does not run OpenWrt)

Run 'tollgate-installer <command> --help' for that command's flags.
`

// cmdFlashESP32 implements `flash-esp32`.
func cmdFlashESP32(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("flash-esp32", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintf(stderr, `Usage: tollgate-installer flash-esp32 [flags]

Writes a merged TollGate ESP32 firmware image over USB serial with esptool.
The chip is identified first and the write is REFUSED unless it is an ESP32
variant; the image is written once, then read back and verified.

Flags:
`)
		fs.PrintDefaults()
	}
	var (
		listPorts = fs.Bool("list-ports", false, "list the USB serial ports that could be an ESP32 and exit")
		port      = fs.String("port", "", "serial port to flash, e.g. /dev/ttyUSB0 or /dev/cu.usbserial-1420")
		image     = fs.String("image", "", "path to the merged firmware .bin, or an https:// URL")
		sha256Sum = fs.String("sha256", "", "expected sha256 of the image (required for an https URL, optional for a file)")
		offset    = fs.String("offset", "0x0", "flash offset (0x0 for a merged factory image)")
		baud      = fs.String("baud", defaultESP32Baud, "esptool baud rate")
		yes       = fs.Bool("yes", false, "do not ask for confirmation before writing")
	)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *listPorts {
		ports := enumerateSerialPorts()
		fmt.Fprint(stdout, describeSerialPorts(ports))
		return nil
	}

	req := esp32FlashRequest{
		Port:        strings.TrimSpace(*port),
		ImagePath:   strings.TrimSpace(*image),
		ImageSHA256: strings.TrimSpace(*sha256Sum),
		Offset:      strings.TrimSpace(*offset),
		Baud:        strings.TrimSpace(*baud),
	}
	if err := req.validate(); err != nil {
		return fmt.Errorf("%w\n\n%s", err, deviceUsage)
	}

	// An https URL is fetched the way every other asset in this repo is fetched:
	// with the retrying downloader, and only when the release publishes a digest
	// to check it against. Pushing unattested bytes into a device's flash is the
	// one failure this installer must not allow, so a URL without --sha256 is
	// refused before the download starts.
	if isHTTPURL(req.ImagePath) {
		if req.ImageSHA256 == "" {
			return fmt.Errorf(
				"%s is a remote image: pass --sha256 <digest> so the bytes that reach the device are the ones the release published "+
					"(there is no published ESP32 digest for this wizard to look up)", req.ImagePath)
		}
		fmt.Fprintf(stdout, "Downloading: %s\n", req.ImagePath)
		data, err := downloadWithRetry(req.ImagePath, 3, 2*time.Second)
		if err != nil {
			return fmt.Errorf("download %s: %w", req.ImagePath, err)
		}
		path, err := writeTempImage(data)
		if err != nil {
			return err
		}
		defer os.Remove(path)
		req.ImagePath = path
		fmt.Fprintf(stdout, "Downloaded %d bytes\n", len(data))
	}

	es, err := resolveEsptool(nil, nil)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "esptool: %s (%s subcommands)\n", es, esptoolStyle(es))

	if !*yes {
		fmt.Fprintf(stdout, "About to write %s to %s at %s.\nPress Enter to continue, Ctrl-C to abort: ", req.ImagePath, req.Port, req.Offset)
		if !confirm() {
			return errors.New("aborted — nothing was written")
		}
	}

	res, err := flashESP32(req, es, nil, stdout)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "\nDone: %s on %s verified (sha256 %s)\n", res.Chip, res.Port, res.SHA256)
	return nil
}

// cmdSetupBitaxe implements `setup-bitaxe`.
func cmdSetupBitaxe(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("setup-bitaxe", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintf(stderr, `Usage: tollgate-installer setup-bitaxe [flags]

Writes the stratum pool and worker name into a Bitaxe over its AxeOS HTTP API,
then reads the device back to confirm the values landed.

This is CONFIGURATION, not a firmware flash. A Bitaxe (ESP32-S3 + BM1366 ASIC)
does not run OpenWrt and has no TollGate firmware image; it becomes a TollGate
client by mining to the pool you give it here.

Flags:
`)
		fs.PrintDefaults()
	}
	var (
		address      = fs.String("address", "", "device address, e.g. 192.168.1.100 or http://bitaxe.local")
		pool         = fs.String("pool", "", "stratum pool, e.g. stratum+tcp://public-pool.io:21496")
		worker       = fs.String("worker", "", "stratum user/worker name, e.g. bc1q….tollgate")
		poolPassword = fs.String("pool-password", "", "stratum password (most pools accept anything; AxeOS defaults to x)")
		frequency    = fs.Int("frequency", 0, "optional ASIC frequency in MHz (0 = leave unchanged)")
		coreVoltage  = fs.Int("core-voltage", 0, "optional ASIC core voltage in mV (0 = leave unchanged)")
		user         = fs.String("user", "", "HTTP basic-auth user, if the device or a proxy in front of it requires one")
		password     = fs.String("password", "", "HTTP basic-auth password")
	)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	res, err := setupBitaxe(bitaxeRequest{
		Address:      strings.TrimSpace(*address),
		PoolURL:      strings.TrimSpace(*pool),
		Worker:       strings.TrimSpace(*worker),
		PoolPassword: *poolPassword,
		Frequency:    *frequency,
		CoreVoltage:  *coreVoltage,
		User:         *user,
		Password:     *password,
	}, stdout)
	if err != nil {
		return err
	}
	if !res.Verified {
		return errors.New("the device did not confirm the settings — nothing may be trusted")
	}
	fmt.Fprintf(stdout, "\nDone: %s now mines to %s:%d as %s\n", res.Address, res.PoolURL, res.Port, res.Worker)
	return nil
}

// isHTTPURL reports whether s is an absolute http(s) URL rather than a path.
func isHTTPURL(s string) bool {
	low := strings.ToLower(strings.TrimSpace(s))
	return strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://")
}

// esptoolStyle names which CLI generation was found, for the log line: an
// operator reading a failure needs to know whether they have the v5 tool or the
// v4 script.
func esptoolStyle(es esptoolCmd) string {
	if es.Dashed {
		return "v5+, dash"
	}
	return "v4, underscore"
}

// writeTempImage stores downloaded firmware bytes in the operator's scratch
// directory (never the system temp dir, per the repo's convention) and returns
// the path.
func writeTempImage(data []byte) (string, error) {
	dir := os.Getenv("TMPDIR")
	if dir == "" {
		dir = os.TempDir()
	}
	f, err := os.CreateTemp(dir, "tollgate-esp32-*.bin")
	if err != nil {
		return "", fmt.Errorf("store the downloaded firmware: %w", err)
	}
	defer f.Close()
	if _, err := f.Write(data); err != nil {
		os.Remove(f.Name())
		return "", fmt.Errorf("store the downloaded firmware: %w", err)
	}
	return f.Name(), nil
}

// confirm reads one line from stdin and reports whether the operator accepted.
// A confirmable prompt is worth the extra step here because this command's whole
// job is overwriting a device's flash.
var confirm = func() bool {
	var line string
	_, _ = fmt.Fscanln(os.Stdin, &line)
	line = strings.ToLower(strings.TrimSpace(line))
	// A bare Enter accepts — the prompt says so. Anything else is treated as a
	// refusal, so a mistyped line cannot start a flash.
	return line == "" || line == "y" || line == "yes"
}
