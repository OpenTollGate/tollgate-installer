package app

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// espImageChip, espImageChipName and the header offsets live in
// device_serial.go: these tests exercise the shipped parser, not a copy of it.
//
// Measured against `tollgate-esp32`'s `make merge-bin` output
// (build/tollgate-esp32-full.bin, 1456688 bytes): magic 0xe9 at offset 0, chip
// id 0x0009 at offset 12, which is esp32s3.

// syntheticESPImage builds a minimal byte blob with a valid image header for the
// given chip id, so the parser can be tested without shipping a real firmware.
func syntheticESPImage(chipID uint16) []byte {
	b := make([]byte, 64)
	b[0] = espImageMagic
	binary.LittleEndian.PutUint16(b[espChipIDOffset:espChipIDOffset+2], chipID)
	return b
}

func writeTempESPImage(t *testing.T, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "image.bin")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write image: %v", err)
	}
	return path
}

// The parser must read the real thing, not just a synthetic header: this is the
// assertion that ties the installer to the artifact another repository produces.
func TestESPImageChipReadsEveryKnownChip(t *testing.T) {
	for id, want := range espImageChipName {
		got, ok := espImageChip(syntheticESPImage(id))
		if !ok || got != want {
			t.Errorf("chip id 0x%04x = %q,%v; want %q,true", id, got, ok, want)
		}
	}
}

// Anything that is not an ESP image must be reported as unknown. Guessing here
// would let a wrong file through the very check that exists to stop it.
func TestESPImageChipRefusesNonImages(t *testing.T) {
	cases := map[string][]byte{
		"empty":           {},
		"too short":       {0xE9, 0x00},
		"wrong magic":     append([]byte{0x00}, make([]byte, 63)...),
		"unknown chip id": syntheticESPImage(0x00FF),
		"plain text file": []byte("this is not a firmware image at all, not even close"),
	}
	for name, data := range cases {
		if _, ok := espImageChip(data); ok {
			t.Errorf("%s: reported a chip for something that is not an ESP image", name)
		}
	}
}

// The hazard this closes.
//
// tollgate-esp32's merge target bakes `--chip esp32s3` into the image, while
// isESP32Chip() accepts any ESP32-* variant. Before this check, an ESP32-C3
// passed the brick guard and received an esp32s3 image it cannot boot. The
// image header says which chip it was built for, so the two can be compared
// instead of assumed.
func TestESPImageChipDistinguishesVariants(t *testing.T) {
	s3, ok := espImageChip(syntheticESPImage(0x0009))
	if !ok || s3 != "ESP32-S3" {
		t.Fatalf("esp32s3 image = %q,%v", s3, ok)
	}
	c3, ok := espImageChip(syntheticESPImage(0x0005))
	if !ok || c3 != "ESP32-C3" {
		t.Fatalf("esp32c3 image = %q,%v", c3, ok)
	}
	if s3 == c3 {
		t.Fatal("two different chips produced the same name; the comparison would be vacuous")
	}
	// Both are "an ESP32" to the existing guard, which is exactly why the guard
	// alone could not catch this.
	if !isESP32Chip(s3) || !isESP32Chip(c3) {
		t.Fatal("precondition: both variants pass isESP32Chip, which is the hazard")
	}
}

// A merged factory image that was really produced by tollgate-esp32 must be
// accepted as an esp32s3 image. The fixture is optional so the test does not
// depend on another checkout existing.
func TestESPImageChipReadsARealTollgateImage(t *testing.T) {
	path := os.Getenv("TOLLGATE_MERGED_IMAGE")
	if path == "" {
		t.Skip("TOLLGATE_MERGED_IMAGE is not set; skipping the real-artifact check")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	chip, ok := espImageChip(data)
	if !ok {
		t.Fatalf("%s: no ESP image header (first byte 0x%02x)", path, data[0])
	}
	if chip != "ESP32-S3" {
		t.Errorf("%s was built for %q, expected ESP32-S3: tollgate-esp32's merge "+
			"target uses --chip esp32s3", path, chip)
	}
	t.Logf("%s: %d bytes, chip %s, sha256 length %d", path, len(data), chip, 64)
}

// The guard that uses it: a merged image for one chip must be refused on a board
// reporting another, and accepted on a matching board.
func TestESP32FlashRefusesAnImageForAnotherChip(t *testing.T) {
	img := writeTempESPImage(t, syntheticESPImage(0x0009)) // built for ESP32-S3

	// The board says C3. Both pass isESP32Chip, so only the image check stops it.
	fake := &fakeEsptool{answer: map[string]struct {
		out string
		err error
	}{
		"chip-id": {"Detecting chip type... ESP32-C3\n", nil},
	}}
	es := esptoolCmd{Prefix: []string{"esptool"}, Dashed: true}
	var out bytes.Buffer

	_, err := flashESP32(esp32FlashRequest{Port: "/dev/ttyUSB0", ImagePath: img, Offset: "0x0"},
		es, fake.run, &out)
	if err == nil {
		t.Fatal("flashed an ESP32-S3 image onto an ESP32-C3 board; that image cannot boot")
	}
	msg := err.Error()
	for _, want := range []string{"ESP32-S3", "ESP32-C3"} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal does not name %q, so the operator cannot tell which side is wrong: %s", want, msg)
		}
	}
	if fake.sub("write-flash") != nil {
		t.Error("write-flash ran despite the chip mismatch")
	}
}

func TestESP32FlashAcceptsAMatchingChip(t *testing.T) {
	img := writeTempESPImage(t, syntheticESPImage(0x0009)) // ESP32-S3

	fake := &fakeEsptool{answer: map[string]struct {
		out string
		err error
	}{
		"chip-id":      {"Detecting chip type... ESP32-S3\n", nil},
		"write-flash":  {"Writing at 0x0... (100 %)\nHash of data verified.\n", nil},
		"verify-flash": {"Verifying 0x40 bytes at 0x0...\n", nil},
	}}
	es := esptoolCmd{Prefix: []string{"esptool"}, Dashed: true}
	var out bytes.Buffer

	res, err := flashESP32(esp32FlashRequest{Port: "/dev/ttyUSB0", ImagePath: img, Offset: "0x0"},
		es, fake.run, &out)
	if err != nil {
		t.Fatalf("a matching image was refused: %v\n%s", err, out.String())
	}
	if !strings.Contains(strings.ToUpper(res.Chip), "ESP32-S3") {
		t.Errorf("result chip = %q, want the ESP32-S3 that was detected", res.Chip)
	}
}
