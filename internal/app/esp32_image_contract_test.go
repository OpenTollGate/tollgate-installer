package app

import (
	"errors"
	"strings"
	"testing"
)

// The two halves of the ESP32 story live in different repositories and have
// never been run together. tollgate-esp32's `make merge-bin` bakes a chip type
// into the image; this installer checks the chip on the other end. These tests
// pin where those two facts meet, because a mismatch is a brick rather than an
// error message.
//
// What the ESP32 repo produces (Makefile:215):
//
//	python3 -m esptool --chip esp32s3 merge_bin -o build/tollgate-esp32-full.bin \
//	  --flash_mode dio --flash_size 16MB --flash_freq 80m \
//	  0x0 build/bootloader/bootloader.bin \
//	  0x8000 build/partition_table/partition-table.bin \
//	  0x10000 build/esp32-tollgate.bin
//
// So: the merged image goes at 0x0, and the chip it was merged for is esp32s3.

// A merged image goes at 0x0. A bare application image belongs at 0x10000. Both
// must be written where the caller asked, because the caller is the only party
// that knows which kind of image it handed over.
func TestESP32WriteUsesTheRequestedOffset(t *testing.T) {
	for _, offset := range []string{"0x0", "0x10000"} {
		img := writeTempBin(t, []byte("firmware-bytes"))
		fake := &fakeEsptool{answer: map[string]struct {
			out string
			err error
		}{
			"chip-id":      {"Detecting chip type... ESP32-S3\n", nil},
			"write-flash":  {"Writing at " + offset + "... (100 %)\nHash of data verified.\n", nil},
			"verify-flash": {"Verifying 0xe bytes at " + offset + "...\n", nil},
		}}
		es := esptoolCmd{Prefix: []string{"esptool"}, Dashed: true}
		var out strings.Builder
		if _, err := flashESP32(esp32FlashRequest{Port: "/dev/ttyUSB0", ImagePath: img, Offset: offset},
			es, fake.run, &out); err != nil {
			t.Fatalf("offset %s: %v\n%s", offset, err, out.String())
		}
		// argv: esptool --port P --baud B write-flash <offset> <image>
		write := fake.sub("write-flash")
		if len(write) < 7 || write[6] != offset {
			t.Errorf("offset %s not passed to write-flash; argv was %v", offset, write)
		}
	}
}

// The hazard this file exists for.
//
// The ESP32 repo merges for --chip esp32s3. isESP32Chip accepts any ESP32-*
// variant, so an ESP32-C3 or ESP32-S2 passes the brick guard and receives an
// image it cannot boot. The guard is doing its documented job — it refuses
// ESP8266 and other non-ESP32 silicon — but its job is not the same as "this
// image matches this board".
//
// This test asserts the current behaviour deliberately. It is a record, not a
// fix: it exists so the gap is visible in the test suite rather than only in a
// pull request description, and so whoever closes it changes this test on
// purpose instead of discovering the behaviour by accident.
//
// Closing it needs one of:
//   - the ESP32 repo naming the chip in the artifact (tollgate-esp32-full-esp32s3.bin);
//   - a required --expect-chip on the installer, compared against the detected
//     chip, refused on mismatch;
//   - both.
func TestESP32ChipGuardAcceptsAMismatchedVariant(t *testing.T) {
	// Every one of these passes today. Only the first is safe for the image
	// tollgate-esp32's merge-bin target produces.
	mismatchedButAccepted := []string{"ESP32-C3", "ESP32-S2", "ESP32-C6", "ESP32-H2"}
	for _, chip := range mismatchedButAccepted {
		if !isESP32Chip(chip) {
			t.Errorf("%s is unexpectedly refused; the hazard has been closed "+
				"and this test should be updated to assert the refusal", chip)
		}
	}

	// The guard still refuses what it was written to refuse. If this starts
	// failing, the chip check has been weakened and that is worse than the
	// mismatch above.
	for _, chip := range []string{"ESP8266", "ESP8266EX", "", "RP2040"} {
		if isESP32Chip(chip) {
			t.Errorf("%q must not be accepted as an ESP32 target", chip)
		}
	}
}

// The write invocation re-detects the chip because no --chip is passed, even
// though the chip was already identified moments earlier. That is a redundant
// detection on a link that has just been opened, and it is also the place a
// future --expect-chip check would belong.
//
// Asserts current behaviour: no --chip on write-flash.
func TestESP32WriteDoesNotPassTheAlreadyDetectedChip(t *testing.T) {
	img := writeTempBin(t, []byte("firmware-bytes"))
	fake := &fakeEsptool{answer: map[string]struct {
		out string
		err error
	}{
		"chip-id":      {"Detecting chip type... ESP32-S3\n", nil},
		"write-flash":  {"Writing at 0x0... (100 %)\n", nil},
		"verify-flash": {"Verifying 0xe bytes at 0x0...\n", nil},
	}}
	es := esptoolCmd{Prefix: []string{"esptool"}, Dashed: true}
	var out strings.Builder
	if _, err := flashESP32(esp32FlashRequest{Port: "/dev/ttyUSB0", ImagePath: img, Offset: "0x0"},
		es, fake.run, &out); err != nil {
		t.Fatalf("flashESP32: %v\n%s", err, out.String())
	}
	joined := strings.Join(fake.sub("write-flash"), " ")
	if strings.Contains(joined, "--chip") {
		t.Errorf("write-flash now passes --chip. That may be the fix for the "+
			"mismatch hazard — re-check TestESP32ChipGuardAcceptsAMismatchedVariant. argv: %s", joined)
	}
}

// A board running its firmware is not in download mode, and esptool cannot
// reach the bootloader. This is the most common way a flash fails in the field,
// and it is measured rather than imagined: the transcript below is esptool
// v5.7.0 against a real ESP32 on /dev/ttyACM0 that had already booted.
//
// The error has to say something an operator can act on. "No serial data
// received" alone sends people to look at cables, when the fix is usually to
// hold BOOT or let esptool reset the board.
func TestESP32RefusesToFlashAConnectedButBootedBoard(t *testing.T) {
	img := writeTempBin(t, []byte("firmware-bytes"))
	// Verbatim esptool v5.7.0 output, exit non-zero.
	v5NoBootloader := "esptool v5.7.0\n" +
		"Serial port /dev/ttyACM0:\n" +
		"Connecting......................................\n" +
		"\n" +
		"ERROR: A fatal error occurred: Failed to connect to Espressif device: No serial data received.\n"

	fake := &fakeEsptool{answer: map[string]struct {
		out string
		err error
	}{
		"chip-id": {v5NoBootloader, errors.New("exit status 2")},
	}}
	es := esptoolCmd{Prefix: []string{"esptool"}, Dashed: true}
	var out strings.Builder
	_, err := flashESP32(esp32FlashRequest{Port: "/dev/ttyACM0", ImagePath: img, Offset: "0x0"},
		es, fake.run, &out)
	if err == nil {
		t.Fatal("a board that never answered must not be written to")
	}
	msg := err.Error()
	for _, want := range []string{"cannot talk to the chip", "/dev/ttyACM0", "download mode"} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal does not mention %q; a bare esptool error leaves the "+
				"operator guessing. Message:\n%s", want, msg)
		}
	}
	if got := fake.sub("write-flash"); got != nil {
		t.Errorf("write-flash ran against an unresponsive board: %v", got)
	}
	if got := fake.sub("verify-flash"); got != nil {
		t.Errorf("verify-flash ran against an unresponsive board: %v", got)
	}
}
