package app

// ESP32 serial flashing — the one device this wizard drives that is NOT reached
// over SSH.
//
// A router is deployed by copying packages over SSH and (optionally) running
// sysupgrade. An ESP32 has no OpenWrt and no SSH: the only way in is the ROM
// bootloader on a USB serial port, driven by esptool. That makes this a real
// FLASH operation (bytes are written to the device's flash), which is why the
// command is called flash-esp32 and not something softer.
//
// Everything external is injected so the whole path is unit-tested without
// hardware and without esptool installed:
//
//   - port enumeration reads /dev plus sysfs, and serialPortsIn takes both roots;
//   - esptool discovery takes a lookPath and a runner;
//   - the flash sequence takes an esptoolCmd and a runner.
//
// The refusal that matters: esptool also talks to the ESP8266 and to Espressif
// chips that are not ESP32 variants. Writing a TollGate ESP32 image over one of
// those is a brick, so the chip reported by the bootloader banner is checked
// BEFORE the write, and a non-ESP32 chip stops the run.

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// ─── Serial port enumeration ────────────────────────────────────────────────

// serialPort is one candidate serial device: its path plus the USB identity, when
// the platform exposes it (Linux sysfs does; macOS does not, so VID/PID are empty
// there and the name pattern is the only hint available).
type serialPort struct {
	Path string
	VID  string // lowercase hex, e.g. "10c4"; "" when unknown
	PID  string
	// Verified is true when the port's USB vendor ID was read and is a known
	// USB-serial bridge or a native Espressif USB-JTAG peripheral. An unverified
	// port is still offered — on macOS there is no VID to read — but it is
	// reported as unverified so an operator can tell the two apart.
	Verified bool
}

// usbSerialVP is the set of USB vendor IDs that plausibly carry an ESP32.
//
//	10c4  Silicon Labs CP210x  (common on ESP32 dev boards)
//	1a86  WCH CH340/CH343/CH9102
//	0403  FTDI FT232
//	303a  Espressif — the ESP32-S3/C3/C6 native USB-Serial-JTAG peripheral
//
// A port whose vendor ID is read and is NOT in this set is dropped: a random
// ttyUSB from an unrelated LTE modem must never be offered as "your ESP32".
var usbSerialVP = map[string]bool{
	"10c4": true,
	"1a86": true,
	"0403": true,
	"303a": true,
}

// usbSerialPortNameRe matches the device-node names a USB serial adapter gets:
//
//	Linux:   ttyUSB0, ttyACM0
//	macOS:   cu.usbserial-1420, cu.usbmodem1101, cu.SLAB_USBtoUART,
//	         cu.wchusbserial1420, tty.usbserial-1420
//
// It deliberately does not match ttyS0/ttyAMA0 (on-board UARTs) or tty0, which is
// a virtual console.
var usbSerialPortNameRe = regexp.MustCompile(
	`^(ttyUSB\d+|ttyACM\d+|tty\.(usbserial|usbmodem)[\w.-]*|cu\.(usbserial|usbmodem|SLAB_USBtoUART|wchusbserial)[\w.-]*)$`)

// filterSerialPorts keeps the ports that could plausibly be an ESP32 and drops
// everything else. Table-tested: this is the function that decides what an
// operator is offered, so it must not silently widen.
func filterSerialPorts(in []serialPort) []serialPort {
	out := make([]serialPort, 0, len(in))
	seen := map[string]bool{}
	for _, p := range in {
		path := strings.TrimSpace(p.Path)
		if path == "" || seen[path] {
			continue
		}
		if !usbSerialPortNameRe.MatchString(filepath.Base(path)) {
			continue
		}
		vid := strings.ToLower(strings.TrimSpace(p.VID))
		if vid != "" && !usbSerialVP[vid] {
			continue
		}
		p.Path = path
		p.VID = vid
		p.PID = strings.ToLower(strings.TrimSpace(p.PID))
		p.Verified = vid != ""
		seen[path] = true
		out = append(out, p)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// usbDeviceIDPaths are the directories, relative to a tty node's `device` link,
// where the Linux kernel exposes the USB device's idVendor/idProduct. sysfs links
// the interface directory (`…/1-1.2:1.0`) and the device directory sits two levels
// above it (`…/1-1.2`); the shorter shapes are tried first so a fixture only has
// to model one.
//
// The link MUST be resolved before walking up: filepath.Join collapses a literal
// ".." lexically, which would stop at the tty node instead of the USB device.
var usbDeviceIDPaths = []string{"..", "../..", "."}

// serialPortsIn lists candidate ports from a /dev directory and a sysfs root.
// Both roots are parameters so a test can point at a fixture tree instead of the
// machine it runs on.
func serialPortsIn(devDir, sysRoot string) []serialPort {
	entries, err := os.ReadDir(devDir)
	if err != nil {
		return nil
	}
	var raw []serialPort
	for _, e := range entries {
		name := e.Name()
		if !usbSerialPortNameRe.MatchString(name) {
			continue
		}
		p := serialPort{Path: filepath.Join(devDir, name)}
		if sysRoot != "" {
			if vid, pid := sysfsUSBIDs(sysRoot, name); vid != "" {
				p.VID, p.PID = vid, pid
			}
		}
		raw = append(raw, p)
	}
	return filterSerialPorts(raw)
}

// sysfsUSBIDs reads the USB vendor and product id of the device behind a tty
// node, or ("","") when the platform or the node does not expose them.
func sysfsUSBIDs(sysRoot, ttyName string) (string, string) {
	link := filepath.Join(sysRoot, "class", "tty", ttyName, "device")
	resolved, err := filepath.EvalSymlinks(link)
	if err != nil {
		return "", ""
	}
	for _, rel := range usbDeviceIDPaths {
		dir := filepath.Join(resolved, rel)
		data, err := os.ReadFile(filepath.Join(dir, "idVendor"))
		if err != nil {
			continue
		}
		return strings.TrimSpace(string(data)), readTrimmed(filepath.Join(dir, "idProduct"))
	}
	return "", ""
}

// readTrimmed reads a file and trims whitespace, or returns "".
func readTrimmed(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// enumerateSerialPorts is the production wrapper: /dev plus /sys on Linux, /dev
// alone elsewhere (macOS has no sysfs, so ports come back unverified).
var enumerateSerialPorts = func() []serialPort {
	sysRoot := ""
	if info, err := os.Stat("/sys/class/tty"); err == nil && info.IsDir() {
		sysRoot = "/sys"
	}
	return serialPortsIn("/dev", sysRoot)
}

// describeSerialPorts renders the port list for the operator, naming which
// ports were identified by USB vendor id and which are only name-matched.
func describeSerialPorts(ports []serialPort) string {
	if len(ports) == 0 {
		return "No USB serial ports found. Connect the board with a data cable " +
			"(a charge-only cable has no data lines) and try again."
	}
	var b strings.Builder
	for _, p := range ports {
		b.WriteString("  " + p.Path)
		if p.Verified {
			b.WriteString("  (USB " + p.VID + ":" + p.PID + " — known USB-serial bridge)")
		} else {
			b.WriteString("  (name-matched only — USB id not readable on this platform; verify it is your board)")
		}
		b.WriteString("\n")
	}
	return b.String()
}

// ─── esptool discovery ───────────────────────────────────────────────────────

// esptoolCmd is how esptool is invoked on this machine. The v5 release renamed
// the CLI from esptool.py to esptool and switched subcommands from underscores to
// dashes (flash_id → flash-id), so both spellings are modelled rather than
// assumed: a v4 install is still common and is what "pip install esptool" gave
// people for years.
type esptoolCmd struct {
	Prefix []string // e.g. {"esptool"}, {"esptool.py"}, {"python3","-m","esptool"}
	Dashed bool     // true for v5 (dash subcommands), false for v4 (underscores)
}

// String renders the invocation, for messages and the job log.
func (e esptoolCmd) String() string { return strings.Join(e.Prefix, " ") }

// sub maps a canonical (dash-spelled) subcommand to this tool's spelling.
func (e esptoolCmd) sub(name string) string {
	if e.Dashed {
		return strings.ReplaceAll(name, "_", "-")
	}
	return strings.ReplaceAll(name, "-", "_")
}

// argv builds a full argument vector: prefix, then the given arguments.
func (e esptoolCmd) argv(args ...string) []string {
	out := make([]string, 0, len(e.Prefix)+len(args))
	out = append(out, e.Prefix...)
	return append(out, args...)
}

// exec splits an invocation into the binary to run and the arguments after it.
// Prefix[0] is the executable (esptool / esptool.py / python3); the rest of the
// prefix is argv, so it must not be repeated when the binary is named separately.
func (e esptoolCmd) exec(rest ...string) (string, []string) {
	args := make([]string, 0, len(e.Prefix)-1+len(rest))
	args = append(args, e.Prefix[1:]...)
	return e.Prefix[0], append(args, rest...)
}

// commandRunner runs an esptool invocation and returns its combined output. It
// is the seam the tests replace: no test shells out to a real esptool.
type commandRunner func(name string, args ...string) (string, error)

// execRunner is the production runner.
func execRunner(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).CombinedOutput()
	return string(out), err
}

// esptoolInstallHint is the exact remedy printed when no esptool can be found.
// It names both routes because modern distros mark the system Python
// externally-managed (PEP 668) and refuse a plain pip install.
const esptoolInstallHint = "install it, then re-run:\n" +
	"  pipx install esptool\n" +
	"or, in a virtualenv:\n" +
	"  python3 -m venv .venv && . .venv/bin/activate && pip install esptool"

// esptoolVersionRe reads the major version out of either spelling's banner:
//
//	esptool v5.0.0          (v5)
//	esptool.py v4.7.0      (v4)
var esptoolVersionRe = regexp.MustCompile(`(?m)^esptool(?:\.py)?\s+v?(\d+)\.`)

// esptoolCandidates is the discovery order: the v5 console script, the v4 script
// name, then the module form (which is what works when neither script is on PATH
// but the package is importable).
var esptoolCandidates = [][]string{
	{"esptool"},
	{"esptool.py"},
	{"python3", "-m", "esptool"},
}

// resolveEsptool finds an esptool on this machine and works out which CLI
// generation it is. It returns an error naming every candidate it tried and the
// exact install command — never a bare "not found".
//
// Each candidate must survive a `version` probe that prints esptool's banner. A
// binary that exists but cannot run (the `python3 -m esptool` form without the
// package installed) is NOT a found esptool: reporting it would send the operator
// into a flash that dies on the first subcommand.
func resolveEsptool(lookPath func(string) (string, error), run commandRunner) (esptoolCmd, error) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	if run == nil {
		run = execRunner
	}
	var tried, notes []string
	for _, prefix := range esptoolCandidates {
		if _, err := lookPath(prefix[0]); err != nil {
			tried = append(tried, strings.Join(prefix, " "))
			continue
		}
		cmd := esptoolCmd{Prefix: prefix, Dashed: true}
		name, args := cmd.exec("version")
		out, err := run(name, args...)
		m := esptoolVersionRe.FindStringSubmatch(out)
		if err != nil || m == nil {
			notes = append(notes, fmt.Sprintf("%s exists but does not run esptool", strings.Join(prefix, " ")))
			continue
		}
		major, _ := strconv.Atoi(m[1])
		cmd.Dashed = major >= 5
		return cmd, nil
	}
	detail := ""
	if len(notes) > 0 {
		detail = "\n" + strings.Join(notes, "; ") + "."
	}
	return esptoolCmd{}, fmt.Errorf(
		"esptool is not installed or not on PATH (tried: %s).%s\n%s",
		strings.Join(tried, ", "), detail, esptoolInstallHint)
}

// ─── Chip identification and the refusal ─────────────────────────────────────

// esptoolChipRe matches the bootloader banner of both CLI generations:
//
//	v4:  Chip is ESP32-C3 (QFN32) (revision v0.4)
//	v5:  Detecting chip type... ESP32-C3
//
// The capture is the chip family name only.
var (
	esptoolChipIsRe  = regexp.MustCompile(`Chip is ([A-Za-z0-9-]+)`)
	esptoolChipDetRe = regexp.MustCompile(`Detecting chip type\.\.\.\s*([A-Za-z0-9-]+)`)
)

// parseEsptoolChip extracts the chip name esptool detected, or "".
func parseEsptoolChip(out string) string {
	if m := esptoolChipIsRe.FindStringSubmatch(out); m != nil {
		return strings.TrimSpace(m[1])
	}
	if m := esptoolChipDetRe.FindStringSubmatch(out); m != nil {
		return strings.TrimSpace(m[1])
	}
	return ""
}

// isESP32Chip reports whether a banner chip name is an ESP32 variant. esptool
// also speaks ESP8266 (an entirely different chip with a different flash layout)
// and reports it as "ESP8266EX"; that must not pass. The ESP32 family is "ESP32"
// or "ESP32-<variant>" — S2, S3, C2, C3, C6, H2, P4 — so the separator is required
// for a suffixed name and a bare prefix is not enough.
func isESP32Chip(chip string) bool {
	chip = strings.ToUpper(strings.TrimSpace(chip))
	if chip == "ESP32" {
		return true
	}
	return strings.HasPrefix(chip, "ESP32-") && len(chip) > len("ESP32-")
}

// ─── The flash sequence ──────────────────────────────────────────────────────

// esp32FlashRequest is one flash run.
type esp32FlashRequest struct {
	Port string
	// ImagePath is a merged factory image (.bin) written at Offset.
	ImagePath string
	// ImageSHA256, when set, must match the file before anything is written.
	ImageSHA256 string
	// Offset is the flash offset. A merged factory image goes at 0x0; a bare
	// application image would go at 0x10000, which is why this is not hardcoded.
	Offset string
	Baud   string
}

// esp32FlashResult is what the run reports.
type esp32FlashResult struct {
	Chip     string
	Port     string
	SHA256   string
	Verified bool
}

// defaultESP32Baud is esptool's own conservative default raised to a speed every
// ESP32 ROM loader supports. It is overridable for boards that brown out.
const defaultESP32Baud = "460800"

// validate checks a request before any device is touched.
func (r esp32FlashRequest) validate() error {
	if strings.TrimSpace(r.Port) == "" {
		return errors.New("no serial port given — run 'flash-esp32 --list-ports' to see the candidates")
	}
	if strings.TrimSpace(r.ImagePath) == "" {
		return errors.New("no firmware image given — pass --image <path-to-merged-.bin>")
	}
	if _, err := strconv.ParseUint(strings.TrimPrefix(strings.TrimSpace(r.Offset), "0x"), 16, 32); err != nil {
		return fmt.Errorf("flash offset %q is not a hex address (want e.g. 0x0 or 0x10000)", r.Offset)
	}
	return nil
}

// The chip an ESP32 image was built for is recorded inside the image: every
// ESP-IDF application and bootloader image starts with the magic byte 0xE9 and
// carries the chip id at offset 12, little-endian. Reading it is what lets a
// merged factory image be checked against the connected board, instead of
// trusting a filename or asking the operator.
//
// Measured against tollgate-esp32's `make merge-bin` output (1456688 bytes):
// header 0xe9 at offset 0, chip id 0x0009 at offset 12, which is esp32s3.
const (
	espImageMagic   = 0xE9
	espChipIDOffset = 12
)

// espImageChipName maps the chip id in an image header to the family name
// esptool prints in its connect banner, so the two can be compared as strings.
var espImageChipName = map[uint16]string{
	0x0000: "ESP32",
	0x0002: "ESP32-S2",
	0x0005: "ESP32-C3",
	0x0009: "ESP32-S3",
	0x000C: "ESP32-C2",
	0x000D: "ESP32-C6",
	0x0010: "ESP32-H2",
}

// espImageChip reports the chip family an image was built for. A non-image (a
// data blob, a truncated download) returns ok=false rather than guessing:
// callers must treat that as "unknown", never as "matches".
func espImageChip(data []byte) (name string, ok bool) {
	if len(data) < espChipIDOffset+2 || data[0] != espImageMagic {
		return "", false
	}
	id := binary.LittleEndian.Uint16(data[espChipIDOffset : espChipIDOffset+2])
	name, known := espImageChipName[id]
	return name, known
}

// flashESP32 runs the whole sequence against one port: read the chip identity,
// refuse anything that is not an ESP32, write the image, then verify it back.
//
// The chip check is not decoration. esptool happily connects to an ESP8266 and
// will write an ESP32 image over it; the result does not boot and there is no
// recovery without a serial re-flash of the right image. Checking the banner
// first costs one handshake and removes that whole failure class.
func flashESP32(req esp32FlashRequest, es esptoolCmd, run commandRunner, out io.Writer) (esp32FlashResult, error) {
	if err := req.validate(); err != nil {
		return esp32FlashResult{}, err
	}
	if run == nil {
		run = execRunner
	}
	if out == nil {
		out = io.Discard
	}
	baud := strings.TrimSpace(req.Baud)
	if baud == "" {
		baud = defaultESP32Baud
	}
	offset := strings.TrimSpace(req.Offset)

	info, err := os.Stat(req.ImagePath)
	if err != nil {
		return esp32FlashResult{}, fmt.Errorf("firmware image %q: %w", req.ImagePath, err)
	}
	if info.IsDir() {
		return esp32FlashResult{}, fmt.Errorf("firmware image %q is a directory", req.ImagePath)
	}
	data, err := os.ReadFile(req.ImagePath)
	if err != nil {
		return esp32FlashResult{}, fmt.Errorf("read firmware image %q: %w", req.ImagePath, err)
	}
	sum := sha256.Sum256(data)
	imageSum := hex.EncodeToString(sum[:])
	if want := strings.TrimSpace(req.ImageSHA256); want != "" && !strings.EqualFold(want, imageSum) {
		return esp32FlashResult{}, fmt.Errorf(
			"firmware image sha256 mismatch: expected %s, the file is %s — refusing to flash it", want, imageSum)
	}
	fmt.Fprintf(out, "Image: %s (%d bytes, sha256 %s)\n", req.ImagePath, len(data), imageSum)

	// 1. Identify the chip. chip-id works on both CLI generations and its connect
	//    banner carries the family name.
	fmt.Fprintf(out, "Reading chip identity on %s with %s...\n", req.Port, es)
	identifyName, identifyArgs := es.exec(append([]string{"--port", req.Port}, es.sub("chip-id"))...)
	identifyOut, identErr := run(identifyName, identifyArgs...)
	if identErr != nil {
		return esp32FlashResult{}, fmt.Errorf(
			"cannot talk to the chip on %s: %v\n%s\n"+
				"Check the cable (data, not charge-only), the port, and that the board is in download mode.",
			req.Port, identErr, strings.TrimSpace(identifyOut))
	}
	chip := parseEsptoolChip(identifyOut)
	if chip == "" {
		return esp32FlashResult{}, fmt.Errorf(
			"esptool connected on %s but reported no chip name, so the target cannot be confirmed as an ESP32 — refusing to write anything.\n%s",
			req.Port, strings.TrimSpace(identifyOut))
	}
	if !isESP32Chip(chip) {
		return esp32FlashResult{}, fmt.Errorf(
			"the device on %s is %s, which is NOT an ESP32 variant — refusing to write a TollGate ESP32 image over it.\n"+
				"Nothing was written. Point --port at the ESP32's own serial port.",
			req.Port, chip)
	}
	fmt.Fprintf(out, "Chip on %s: %s (ESP32 variant confirmed)\n", req.Port, chip)

	// 1b. Confirm the IMAGE matches this chip. isESP32Chip only answers "is
	//     this an ESP32", which is a different question from "is this the ESP32
	//     this image was built for": tollgate-esp32's merge target bakes
	//     --chip esp32s3 into the image, and an ESP32-C3 passes the variant
	//     check while being unable to boot it. The image carries its own chip
	//     id, so the two can be compared rather than assumed.
	if imageChip, known := espImageChip(data); known {
		if !strings.EqualFold(imageChip, chip) {
			return esp32FlashResult{Chip: chip, Port: req.Port, SHA256: imageSum}, fmt.Errorf(
				"the image %s was built for %s but the board on %s is %s — refusing to write it.\n"+
					"Nothing was written. An image built for another chip does not boot, and there is no "+
					"recovery short of a serial re-flash with the right one.\n"+
					"Use the image built for %s, or connect a %s board.",
				req.ImagePath, imageChip, req.Port, chip, chip, imageChip)
		}
		fmt.Fprintf(out, "Image target: %s (matches the board)\n", imageChip)
	} else {
		// Unknown is not a match. Say so and continue only because an operator
		// may legitimately flash a bare application image whose header this
		// parser does not model; the chip guard above still ran.
		fmt.Fprintf(out, "Image target: not recorded in the file header — chip match not verified\n")
	}

	// 2. Write.
	fmt.Fprintf(out, "Writing %s at %s...\n", req.ImagePath, offset)
	writeArgs := []string{"--port", req.Port, "--baud", baud}
	writeArgs = append(writeArgs, es.sub("write-flash"), offset, req.ImagePath)
	writeName, writeArgv := es.exec(writeArgs...)
	if wout, err := run(writeName, writeArgv...); err != nil {
		return esp32FlashResult{Chip: chip, Port: req.Port, SHA256: imageSum}, fmt.Errorf(
			"esptool failed to write the image to %s: %v\n%s", req.Port, err, strings.TrimSpace(wout))
	}

	// 3. Verify: read the region back off the device and compare it with the
	//    file. esptool also checks the MD5 after a write, but a separate verify
	//    pass is what proves the flash content after the tool has reset the chip.
	fmt.Fprintf(out, "Verifying the written image...\n")
	verifyArgs := []string{"--port", req.Port, "--baud", baud}
	verifyArgs = append(verifyArgs, es.sub("verify-flash"), offset, req.ImagePath)
	verifyName, verifyArgv := es.exec(verifyArgs...)
	vout, err := run(verifyName, verifyArgv...)
	if err != nil {
		return esp32FlashResult{Chip: chip, Port: req.Port, SHA256: imageSum}, fmt.Errorf(
			"the image was written but VERIFICATION FAILED on %s: %v\n%s\n"+
				"Do not trust the device: re-run the flash, and if it fails again check the cable and power.",
			req.Port, err, strings.TrimSpace(vout))
	}
	fmt.Fprintf(out, "Verified: flash content on %s matches %s (sha256 %s)\n", req.Port, req.ImagePath, imageSum)
	return esp32FlashResult{Chip: chip, Port: req.Port, SHA256: imageSum, Verified: true}, nil
}
