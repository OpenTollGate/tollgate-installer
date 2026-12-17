package app

import (
	"strings"
	"testing"
)

// The install step is where the arch gate stops being advice and becomes an
// action, so these tests pin the two silent failures it must not have:
//
//  1. running the installed-file's hash as if it were the artifact's, which
//     would "verify" a download nobody checked; and
//  2. treating a missing SHA256SUM entry as acceptable, which installs bytes
//     the operator never pinned.
//
// They also pin that the command is built from the gate's own answer rather
// than from the caller's wish, so a refused architecture cannot reach argv.

func TestFIPSInstallCommandUsesTheGatesAssetAndInstaller(t *testing.T) {
	cmd, err := fipsInstallCommand("aarch64_cortex-a53", "apk", "0.5.3", "/tmp/fips.apk", "2205c80fc00d4fd9e7dc52334825725a47877ddfd9bde6a3011c3684ed44dc2e")
	if err != nil {
		t.Fatalf("apk-era aarch64 must be installable: %v", err)
	}
	// apk needs --allow-untrusted: the package is not signed by a key the
	// router trusts. The pin below is what replaces the signature, which is
	// why the flag is only defensible alongside a checksum.
	for _, want := range []string{"apk add --allow-untrusted", "/tmp/fips.apk"} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("command %q missing %q", cmd, want)
		}
	}
	if strings.Contains(cmd, "opkg") {
		t.Fatalf("apk era must not emit an opkg command: %q", cmd)
	}
}

func TestFIPSInstallCommandUsesOpkgOnTheOlderEra(t *testing.T) {
	cmd, err := fipsInstallCommand("aarch64_cortex-a53", "opkg", "0.5.3", "/tmp/fips.ipk", strings.Repeat("a", 64))
	if err != nil {
		t.Fatalf("opkg-era aarch64 must be installable: %v", err)
	}
	if !strings.Contains(cmd, "opkg install") {
		t.Fatalf("opkg era must use opkg install: %q", cmd)
	}
	// opkg has no --allow-untrusted equivalent, and inventing one would be a
	// command that fails at the worst moment.
	if strings.Contains(cmd, "--allow-untrusted") {
		t.Fatalf("opkg has no --allow-untrusted; emitting it would not run: %q", cmd)
	}
}

func TestFIPSInstallRefusesAnArchitectureWithNoPackage(t *testing.T) {
	// The refusal must happen HERE, before a command exists to run. If the
	// gate is only consulted by the caller, a future caller that forgets
	// installs a wrong-arch binary.
	cmd, err := fipsInstallCommand("mips_24kc", "opkg", "0.5.3", "/tmp/fips.ipk", strings.Repeat("a", 64))
	if err == nil {
		t.Fatalf("mips_24kc must be refused, got command %q", cmd)
	}
	if !strings.Contains(err.Error(), "mips_24kc") {
		t.Fatalf("the refusal must name the architecture: %v", err)
	}
	if cmd != "" {
		t.Fatalf("a refused architecture must produce NO command, got %q", cmd)
	}
}

func TestFIPSInstallRefusesAnEmptyChecksum(t *testing.T) {
	// Every artifact this role installs must be pinned. An empty pin is the
	// shape that would make --allow-untrusted mean "install whatever arrived".
	for _, sum := range []string{"", "   ", "\n"} {
		if _, err := fipsInstallCommand("aarch64_cortex-a53", "apk", "0.5.3", "/tmp/fips.apk", sum); err == nil {
			t.Fatalf("checksum %q must be refused; an unpinned install is the failure this role exists to prevent", sum)
		}
	}
}

func TestFIPSInstallRefusesAMissingLocalPath(t *testing.T) {
	// Without a staged file the install would run against whatever happens to
	// be at that path, or fail with a message that blames the wrong thing.
	if _, err := fipsInstallCommand("aarch64_cortex-a53", "apk", "0.5.3", "", "2205c80f"); err == nil {
		t.Fatal("an empty local path must be refused")
	}
}

// TestFIPSChecksumGateRefusesAMismatch is the half that actually protects the
// operator: a file that downloaded fine but is not the pinned artifact.
func TestFIPSChecksumGateRefusesAMismatch(t *testing.T) {
	const pinned = "2205c80fc00d4fd9e7dc52334825725a47877ddfd9bde6a3011c3684ed44dc2e"

	if err := fipsChecksumMatches(pinned, pinned); err != nil {
		t.Fatalf("an exact match must pass: %v", err)
	}
	// Case-insensitive: sha256sum lowercases, an operator may paste uppercase.
	if err := fipsChecksumMatches(strings.ToUpper(pinned), pinned); err != nil {
		t.Fatalf("uppercase on-device output must still match: %v", err)
	}
	// The real hazard: a truncated or wrong download.
	if err := fipsChecksumMatches(strings.Repeat("0", 64), pinned); err == nil {
		t.Fatal("a mismatched checksum must be refused, not warned about")
	}
	// An empty on-device read means the hash command failed. That is not a
	// match and must not be treated as one.
	if err := fipsChecksumMatches("", pinned); err == nil {
		t.Fatal("an empty on-device checksum must be refused")
	}
	// A short string is a parse failure, not a hash.
	if err := fipsChecksumMatches("2205c80f", pinned); err == nil {
		t.Fatal("a truncated checksum must be refused")
	}
}

// TestFIPSInstallCommandPinsTheChecksumInTheCommand records that the pin
// travels with the command rather than living only in Go, so a transcript of
// what ran on the router is enough to audit it afterwards.
func TestFIPSInstallCommandPinsTheChecksumInTheCommand(t *testing.T) {
	const sum = "2205c80fc00d4fd9e7dc52334825725a47877ddfd9bde6a3011c3684ed44dc2e"
	cmd, err := fipsInstallCommand("aarch64_cortex-a53", "apk", "0.5.3", "/tmp/fips.apk", sum)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cmd, sum) {
		t.Fatalf("the install command must carry the expected checksum so the device re-verifies before installing: %q", cmd)
	}
	if !strings.Contains(cmd, "sha256sum") {
		t.Fatalf("the command must verify the hash on the device, not trust the transfer: %q", cmd)
	}
}
