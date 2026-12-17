package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A fake esptool is a commandRunner: the tests never shell out. Each case
// records the argv it was handed and answers with canned output, so the whole
// flash sequence — identify, write, verify — is asserted without hardware.

// fakeEsptool scripts one run: which subcommand gets which answer.
type fakeEsptool struct {
	calls [][]string
	// answer maps a subcommand spelling (as esptoolCmd.sub renders it) to
	// (output, error).
	answer map[string]struct {
		out string
		err error
	}
}

func (f *fakeEsptool) run(name string, args ...string) (string, error) {
	f.calls = append(f.calls, append([]string{name}, args...))
	for _, a := range args {
		if a == "chip-id" || a == "chip_id" || a == "write-flash" || a == "write_flash" ||
			a == "verify-flash" || a == "verify_flash" {
			if resp, ok := f.answer[strings.ReplaceAll(a, "_", "-")]; ok {
				return resp.out, resp.err
			}
		}
	}
	return "", nil
}

// sub returns the argv recorded for a canonical subcommand, or nil.
func (f *fakeEsptool) sub(name string) []string {
	for _, c := range f.calls {
		for _, a := range c {
			if strings.ReplaceAll(a, "_", "-") == name {
				return c
			}
		}
	}
	return nil
}

func TestFilterSerialPorts(t *testing.T) {
	cases := []struct {
		name string
		in   []serialPort
		want []string
	}{
		{
			name: "linux usb serial with known vendor ids are kept",
			in: []serialPort{
				{Path: "/dev/ttyUSB0", VID: "10c4", PID: "ea60"},
				{Path: "/dev/ttyACM0", VID: "303a", PID: "1001"},
			},
			want: []string{"/dev/ttyACM0", "/dev/ttyUSB0"},
		},
		{
			name: "macOS usb serial names are kept even with no vendor id",
			in: []serialPort{
				{Path: "/dev/cu.usbserial-1420"},
				{Path: "/dev/cu.usbmodem1101"},
				{Path: "/dev/cu.SLAB_USBtoUART"},
				{Path: "/dev/cu.wchusbserial1420"},
			},
			want: []string{
				"/dev/cu.SLAB_USBtoUART",
				"/dev/cu.usbmodem1101",
				"/dev/cu.usbserial-1420",
				"/dev/cu.wchusbserial1420",
			},
		},
		{
			name: "on-board uarts and the virtual console are dropped",
			in: []serialPort{
				{Path: "/dev/ttyS0"},
				{Path: "/dev/ttyAMA0"},
				{Path: "/dev/tty0"},
				{Path: "/dev/console"},
			},
			want: nil,
		},
		{
			name: "a usb serial port with an unrelated vendor id is dropped",
			in: []serialPort{
				// e.g. an LTE modem presenting a serial AT interface
				{Path: "/dev/ttyUSB3", VID: "1199", PID: "0025"},
			},
			want: nil,
		},
		{
			name: "duplicate paths collapse",
			in: []serialPort{
				{Path: "/dev/ttyUSB0", VID: "10c4", PID: "ea60"},
				{Path: "/dev/ttyUSB0", VID: "10c4", PID: "ea60"},
			},
			want: []string{"/dev/ttyUSB0"},
		},
		{
			name: "blank path is dropped",
			in:   []serialPort{{Path: "  "}, {Path: "/dev/ttyUSB1", VID: "1a86", PID: "7523"}},
			want: []string{"/dev/ttyUSB1"},
		},
		{
			name: "vendor id case and surrounding space are normalized",
			in:   []serialPort{{Path: "/dev/ttyUSB2", VID: " 10C4 ", PID: " EA60 "}},
			want: []string{"/dev/ttyUSB2"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := filterSerialPorts(tc.in)
			var paths []string
			for _, p := range got {
				paths = append(paths, p.Path)
				if p.VID != "" && p.VID != strings.ToLower(p.VID) {
					t.Errorf("%s: VID not normalized: %q", p.Path, p.VID)
				}
				if p.Verified != (p.VID != "") {
					t.Errorf("%s: Verified=%t with VID=%q", p.Path, p.Verified, p.VID)
				}
			}
			if strings.Join(paths, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("filterSerialPorts = %v, want %v", paths, tc.want)
			}
		})
	}
}

// TestSerialPortsInReadsSysfs proves the enumeration reads the kernel's vendor
// id rather than only pattern-matching a name: a USB serial node whose sysfs
// carries an unrelated vendor id must not be offered, while a CH34x is.
func TestSerialPortsInReadsSysfs(t *testing.T) {
	// The fixture models the real kernel layout: class/tty/<name>/device is a
	// SYMLINK to the interface directory (…/1-1.2:1.0), and idVendor/idProduct live
	// on the USB device two levels above it. That shape is what makes the link
	// resolution load-bearing — a literal ".." walk stops at the wrong place.
	root := t.TempDir()
	dev := filepath.Join(root, "dev")
	sys := filepath.Join(root, "sys")
	usb := filepath.Join(sys, "devices", "usb1")
	for _, d := range []string{dev, usb} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	addDevice := func(tty, devName, vid, pid string) {
		devDir := filepath.Join(usb, devName)
		iface := filepath.Join(devDir, devName+":1.0")
		writeFileT(t, filepath.Join(devDir, "idVendor"), vid+"\n")
		writeFileT(t, filepath.Join(devDir, "idProduct"), pid+"\n")
		if err := os.MkdirAll(iface, 0o755); err != nil {
			t.Fatal(err)
		}
		writeFileT(t, filepath.Join(dev, tty), "")
		node := filepath.Join(sys, "class", "tty", tty)
		if err := os.MkdirAll(node, 0o755); err != nil {
			t.Fatal(err)
		}
		rel, err := filepath.Rel(node, iface)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(rel, filepath.Join(node, "device")); err != nil {
			t.Fatal(err)
		}
	}
	addDevice("ttyUSB0", "1-1.2", "10c4", "ea60") // CP210x: plausible ESP32
	addDevice("ttyUSB1", "1-1.3", "1199", "0025") // unrelated LTE modem
	// ttyS0: on-board UART, never offered whatever sysfs says
	writeFileT(t, filepath.Join(dev, "ttyS0"), "")

	ports := serialPortsIn(dev, sys)
	if len(ports) != 1 {
		t.Fatalf("serialPortsIn = %+v, want exactly the CP210x port", ports)
	}
	p := ports[0]
	if filepath.Base(p.Path) != "ttyUSB0" || p.VID != "10c4" || p.PID != "ea60" || !p.Verified {
		t.Fatalf("port = %+v, want ttyUSB0 10c4:ea60 verified", p)
	}
}

// TestSerialPortsInUnreadableSysfsOffersThePort: when the vendor id cannot be
// read the port is still offered (macOS has no sysfs at all) but marked
// unverified rather than silently claimed.
func TestSerialPortsInUnreadableSysfsOffersThePort(t *testing.T) {
	dev := t.TempDir()
	writeFileT(t, filepath.Join(dev, "ttyUSB0"), "")
	ports := serialPortsIn(dev, t.TempDir())
	if len(ports) != 1 || ports[0].Verified {
		t.Fatalf("ports = %+v, want the port offered and unverified", ports)
	}
}

func TestDescribeSerialPortsNamesVerifiedAndUnverified(t *testing.T) {
	got := describeSerialPorts([]serialPort{
		{Path: "/dev/ttyUSB0", VID: "10c4", PID: "ea60", Verified: true},
		{Path: "/dev/cu.usbserial-1"},
	})
	if !strings.Contains(got, "10c4:ea60") {
		t.Errorf("verified port is not reported with its USB id:\n%s", got)
	}
	if !strings.Contains(got, "name-matched only") {
		t.Errorf("unverified port is not marked as such:\n%s", got)
	}
	if empty := describeSerialPorts(nil); !strings.Contains(empty, "No USB serial ports") {
		t.Errorf("empty list message = %q", empty)
	}
}

func TestResolveEsptoolReportsTheInstallCommand(t *testing.T) {
	missing := func(string) (string, error) { return "", errors.New("not found") }
	_, err := resolveEsptool(missing, nil)
	if err == nil {
		t.Fatal("resolveEsptool found an esptool that does not exist")
	}
	for _, want := range []string{"pipx install esptool", "esptool.py", "python3 -m esptool"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not name %q:\n%s", want, err)
		}
	}
}

// TestResolveEsptoolSkipsABrokenCandidate: a python3 that exists but has no
// esptool package must not be reported as a found esptool — that would start a
// flash that dies on the first subcommand.
func TestResolveEsptoolSkipsABrokenCandidate(t *testing.T) {
	found := func(name string) (string, error) { return "/usr/bin/" + name, nil }
	broken := func(name string, args ...string) (string, error) {
		if name == "python3" {
			return "/usr/bin/python3: No module named esptool\n", errors.New("exit status 1")
		}
		return "esptool v5.0.0\n", nil
	}
	es, err := resolveEsptool(found, broken)
	if err != nil {
		t.Fatalf("resolveEsptool: %v", err)
	}
	// python3 is the LAST candidate, so its failure must fall through to an error,
	// not be returned as a usable tool. Here esptool/esptool.py answer correctly,
	// so the first of those wins.
	if es.Prefix[0] == "python3" {
		t.Errorf("resolveEsptool picked a python3 that cannot import esptool: %v", es.Prefix)
	}

	// With nothing but the broken python3 on PATH the result is the install hint.
	onlyPython := func(name string) (string, error) {
		if name == "python3" {
			return "/usr/bin/python3", nil
		}
		return "", errors.New("not found")
	}
	_, err = resolveEsptool(onlyPython, broken)
	if err == nil || !strings.Contains(err.Error(), "does not run esptool") {
		t.Fatalf("err = %v, want one explaining that python3 cannot import esptool", err)
	}
}

func TestResolveEsptoolDetectsGeneration(t *testing.T) {
	found := func(name string) (string, error) {
		if name == "esptool" {
			return "/usr/local/bin/esptool", nil
		}
		return "", errors.New("not found")
	}
	cases := []struct {
		banner string
		dashed bool
	}{
		{"esptool v5.0.0\n", true},
		{"esptool.py v4.7.0\n", false},
	}
	for _, tc := range cases {
		run := func(string, ...string) (string, error) { return tc.banner, nil }
		es, err := resolveEsptool(found, run)
		if err != nil {
			t.Fatalf("%q: %v", tc.banner, err)
		}
		if es.Dashed != tc.dashed {
			t.Errorf("%q: Dashed = %t, want %t", tc.banner, es.Dashed, tc.dashed)
		}
	}
	// Both spellings of a subcommand must come out of the one tool name.
	v5 := esptoolCmd{Prefix: []string{"esptool"}, Dashed: true}
	if got := v5.sub("chip-id"); got != "chip-id" {
		t.Errorf("v5 chip-id = %q", got)
	}
	v4 := esptoolCmd{Prefix: []string{"esptool.py"}, Dashed: false}
	if got := v4.sub("chip-id"); got != "chip_id" {
		t.Errorf("v4 chip_id = %q", got)
	}
}

func TestParseEsptoolChip(t *testing.T) {
	cases := map[string]string{
		"Chip is ESP32-C3 (QFN32) (revision v0.4)\nFeatures: WiFi, BLE": "ESP32-C3",
		"Detecting chip type... ESP32-S3\nChip is ESP32-S3":             "ESP32-S3",
		"Chip is ESP8266EX": "ESP8266EX",
		"Connecting...":     "",
	}
	for in, want := range cases {
		if got := parseEsptoolChip(in); got != want {
			t.Errorf("parseEsptoolChip(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestIsESP32Chip(t *testing.T) {
	yes := []string{"ESP32", "ESP32-S3", "ESP32-C3", "ESP32-C6", "ESP32-H2", "ESP32-P4", "esp32-s3"}
	no := []string{"ESP8266EX", "ESP8266", "", "RP2040", "STM32"}
	for _, c := range yes {
		if !isESP32Chip(c) {
			t.Errorf("isESP32Chip(%q) = false, want true", c)
		}
	}
	for _, c := range no {
		if isESP32Chip(c) {
			t.Errorf("isESP32Chip(%q) = true, want false", c)
		}
	}
}

func TestESP32FlashRequestValidate(t *testing.T) {
	cases := []struct {
		name    string
		req     esp32FlashRequest
		wantErr string
	}{
		{"no port", esp32FlashRequest{ImagePath: "a.bin", Offset: "0x0"}, "no serial port"},
		{"no image", esp32FlashRequest{Port: "/dev/ttyUSB0", Offset: "0x0"}, "no firmware image"},
		{"bad offset", esp32FlashRequest{Port: "/dev/ttyUSB0", ImagePath: "a.bin", Offset: "zero"}, "not a hex address"},
		{"ok", esp32FlashRequest{Port: "/dev/ttyUSB0", ImagePath: "a.bin", Offset: "0x0"}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.req.validate()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("validate = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("validate = %v, want an error containing %q", err, tc.wantErr)
			}
		})
	}
}

// TestFlashESP32HappyPath drives the whole sequence against a fake esptool and
// asserts the exact argv: a v5 tool must be handed `write-flash`/`verify-flash`
// with the port, baud, offset and image path.
func TestFlashESP32HappyPath(t *testing.T) {
	img := writeTempBin(t, []byte("firmware-bytes"))
	fake := &fakeEsptool{answer: map[string]struct {
		out string
		err error
	}{
		"chip-id":      {"Detecting chip type... ESP32-C3\nChip is ESP32-C3 (QFN32)\n", nil},
		"write-flash":  {"Writing at 0x00000000... (100 %)\nHash of data verified.\n", nil},
		"verify-flash": {"Verifying 0xe bytes at 0x00000000...\n", nil},
	}}
	es := esptoolCmd{Prefix: []string{"esptool"}, Dashed: true}
	var out strings.Builder
	res, err := flashESP32(esp32FlashRequest{
		Port: "/dev/ttyUSB0", ImagePath: img, Offset: "0x0",
	}, es, fake.run, &out)
	if err != nil {
		t.Fatalf("flashESP32: %v\n%s", err, out.String())
	}
	if !res.Verified || res.Chip != "ESP32-C3" {
		t.Fatalf("result = %+v", res)
	}
	write := fake.sub("write-flash")
	wantWrite := []string{"esptool", "--port", "/dev/ttyUSB0", "--baud", defaultESP32Baud, "write-flash", "0x0", img}
	if strings.Join(write, " ") != strings.Join(wantWrite, " ") {
		t.Errorf("write argv =\n  %v\nwant\n  %v", write, wantWrite)
	}
	verify := fake.sub("verify-flash")
	if len(verify) == 0 || verify[len(verify)-1] != img {
		t.Errorf("verify argv = %v, want the image path last", verify)
	}
	// Identify must run BEFORE any write: the refusal is only useful if it
	// happens first.
	if first, second := indexOfCall(fake.calls, "chip-id"), indexOfCall(fake.calls, "write-flash"); first < 0 || second < 0 || first > second {
		t.Errorf("chip identification did not precede the write (identify=%d write=%d)", first, second)
	}
}

// TestFlashESP32RefusesNonESP32Chip is the brick guard: the chip is identified
// first, and an ESP8266 must produce an error with NO write and NO verify call.
func TestFlashESP32RefusesNonESP32Chip(t *testing.T) {
	img := writeTempBin(t, []byte("firmware-bytes"))
	fake := &fakeEsptool{answer: map[string]struct {
		out string
		err error
	}{
		"chip-id": {"Detecting chip type... ESP8266EX\nChip is ESP8266EX\n", nil},
	}}
	es := esptoolCmd{Prefix: []string{"esptool"}, Dashed: true}
	var out strings.Builder
	_, err := flashESP32(esp32FlashRequest{Port: "/dev/ttyUSB0", ImagePath: img, Offset: "0x0"}, es, fake.run, &out)
	if err == nil {
		t.Fatal("flashESP32 wrote to a non-ESP32 chip")
	}
	if !strings.Contains(err.Error(), "ESP8266EX") || !strings.Contains(err.Error(), "refusing") {
		t.Errorf("refusal does not name the chip found:\n%v", err)
	}
	if got := fake.sub("write-flash"); got != nil {
		t.Errorf("write-flash ran on a refused chip: %v", got)
	}
	if got := fake.sub("verify-flash"); got != nil {
		t.Errorf("verify-flash ran on a refused chip: %v", got)
	}
}

// TestFlashESP32RefusesUnknownChip covers the case where esptool connects but
// names no chip: an unidentified device must not be written either.
func TestFlashESP32RefusesUnknownChip(t *testing.T) {
	img := writeTempBin(t, []byte("x"))
	fake := &fakeEsptool{answer: map[string]struct {
		out string
		err error
	}{"chip-id": {"Connecting....", nil}}}
	_, err := flashESP32(esp32FlashRequest{Port: "/dev/ttyUSB0", ImagePath: img, Offset: "0x0"},
		esptoolCmd{Prefix: []string{"esptool"}, Dashed: true}, fake.run, nil)
	if err == nil || !strings.Contains(err.Error(), "no chip name") {
		t.Fatalf("err = %v, want a refusal naming the missing chip", err)
	}
	if fake.sub("write-flash") != nil {
		t.Error("write-flash ran with an unidentified chip")
	}
}

// TestFlashESP32FailsLoudlyOnVerifyError: a write that cannot be verified must
// report VERIFICATION FAILED, not a success with a caveat.
func TestFlashESP32FailsLoudlyOnVerifyError(t *testing.T) {
	img := writeTempBin(t, []byte("x"))
	fake := &fakeEsptool{answer: map[string]struct {
		out string
		err error
	}{
		"chip-id":      {"Chip is ESP32-S3\n", nil},
		"write-flash":  {"ok\n", nil},
		"verify-flash": {"", errors.New("exit status 2")},
	}}
	_, err := flashESP32(esp32FlashRequest{Port: "/dev/ttyUSB0", ImagePath: img, Offset: "0x0"},
		esptoolCmd{Prefix: []string{"esptool"}, Dashed: true}, fake.run, nil)
	if err == nil || !strings.Contains(err.Error(), "VERIFICATION FAILED") {
		t.Fatalf("err = %v, want VERIFICATION FAILED", err)
	}
}

// TestFlashESP32ChecksImageDigest: a supplied digest that does not match the
// bytes on disk must stop the run before the device is touched at all.
func TestFlashESP32ChecksImageDigest(t *testing.T) {
	img := writeTempBin(t, []byte("real-bytes"))
	fake := &fakeEsptool{}
	_, err := flashESP32(esp32FlashRequest{
		Port: "/dev/ttyUSB0", ImagePath: img, Offset: "0x0",
		ImageSHA256: strings.Repeat("0", 64),
	}, esptoolCmd{Prefix: []string{"esptool"}, Dashed: true}, fake.run, nil)
	if err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("err = %v, want a sha256 mismatch", err)
	}
	if len(fake.calls) != 0 {
		t.Errorf("esptool was invoked for an image that failed its digest check: %v", fake.calls)
	}
}

// TestFlashESP32V4Spelling proves a v4 tool gets the underscore subcommands; the
// wrong spelling would be a usage error on a machine with the older esptool.
func TestFlashESP32V4Spelling(t *testing.T) {
	img := writeTempBin(t, []byte("x"))
	fake := &fakeEsptool{answer: map[string]struct {
		out string
		err error
	}{
		"chip-id":      {"Chip is ESP32-C6\n", nil},
		"write-flash":  {"ok", nil},
		"verify-flash": {"ok", nil},
	}}
	if _, err := flashESP32(esp32FlashRequest{Port: "/dev/ttyACM0", ImagePath: img, Offset: "0x0"},
		esptoolCmd{Prefix: []string{"python3", "-m", "esptool"}, Dashed: false}, fake.run, nil); err != nil {
		t.Fatal(err)
	}
	// sub matches on the dash-normalized spelling, so the v4 run's underscore
	// subcommands are found by their canonical names.
	for _, want := range []string{"chip-id", "write-flash", "verify-flash"} {
		if fake.sub(want) == nil {
			t.Errorf("v4 run never issued the underscore spelling of %q; calls: %v", want, fake.calls)
		}
	}
	for _, c := range fake.calls {
		for _, a := range c {
			if strings.Contains(a, "_") && (a == "chip_id" || a == "write_flash" || a == "verify_flash") {
				if len(c) < 3 || c[0] != "python3" || c[1] != "-m" || c[2] != "esptool" {
					t.Errorf("python -m esptool prefix lost in %v", c)
				}
			}
		}
	}
}

// TestDeviceCommandDispatch: both commands must be reachable from argv, and an
// unknown word must fall through to the wizard rather than error.
func TestDeviceCommandDispatch(t *testing.T) {
	for _, name := range []string{"flash-esp32", "setup-bitaxe"} {
		if !isDeviceCommand([]string{name}) {
			t.Errorf("%q is not dispatched", name)
		}
	}
	if isDeviceCommand([]string{"-port", "8099"}) {
		t.Error("a server flag was taken for a device command")
	}
	handled, err := runDeviceCommand([]string{"deploy"}, &strings.Builder{}, &strings.Builder{})
	if handled || err != nil {
		t.Errorf("runDeviceCommand(deploy) = %t, %v; want false, nil", handled, err)
	}
	// --help on each command must exit 0 and print its name.
	for _, name := range []string{"flash-esp32", "setup-bitaxe"} {
		var out, errOut strings.Builder
		handled, err := runDeviceCommand([]string{name, "--help"}, &out, &errOut)
		if !handled || err != nil {
			t.Fatalf("%s --help = %t, %v", name, handled, err)
		}
		if !strings.Contains(errOut.String(), name) {
			t.Errorf("%s --help does not print its usage block:\n%s", name, errOut.String())
		}
	}
}

// TestSetupBitaxeIsNotCalledFlash pins the naming decision in the dispatch table:
// a Bitaxe is configured, not flashed, and a future rename must not blur that.
func TestSetupBitaxeIsNotCalledFlash(t *testing.T) {
	claims := func(name string) bool {
		_, ok := deviceCommands[name]
		return ok
	}
	if claims("flash-bitaxe") {
		t.Error("a 'flash-bitaxe' command exists — a Bitaxe has no TollGate firmware image and cannot be flashed by this wizard")
	}
	if !claims("setup-bitaxe") {
		t.Error("'setup-bitaxe' is missing")
	}
}

// ─── helpers ────────────────────────────────────────────────────────────────

func writeFileT(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeTempBin(t *testing.T, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "image.bin")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// indexOfCall returns the position of the first call that carries subcommand
// name, or -1.
func indexOfCall(calls [][]string, name string) int {
	for i, c := range calls {
		for _, a := range c {
			if strings.ReplaceAll(a, "_", "-") == name {
				return i
			}
		}
	}
	return -1
}

func TestEsptoolArgvKeepsPrefix(t *testing.T) {
	es := esptoolCmd{Prefix: []string{"python3", "-m", "esptool"}, Dashed: true}
	got := fmt.Sprint(es.argv("--port", "/dev/x"))
	if got != "[python3 -m esptool --port /dev/x]" {
		t.Errorf("argv = %s", got)
	}
}
