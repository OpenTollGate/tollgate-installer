package app

import (
	"strings"
	"testing"
)

// These pin the three helpers the deploy wiring depends on. Each exists to keep
// a specific silent failure out of step 6.

func TestFIPSAssetNameOrPlaceholderNeverReturnsAnEmptyPath(t *testing.T) {
	// A build that produced a path like "/tmp/" would make the staging step
	// write to a directory, and the failure would surface as a wget error that
	// blames the network.
	got := fipsAssetNameOrPlaceholder("aarch64_cortex-a53", "apk", "0.5.3")
	if got == "" || strings.HasSuffix(got, "/") {
		t.Fatalf("asset name = %q, want a file name", got)
	}
	if !strings.HasSuffix(got, ".apk") {
		t.Fatalf("apk era must yield an .apk name, got %q", got)
	}
	// An architecture with no package still needs a non-empty placeholder so the
	// staging step fails on the GATE with the architecture named, not on a
	// missing path first.
	refused := fipsAssetNameOrPlaceholder("mips_24kc", "opkg", "0.5.3")
	if refused == "" {
		t.Fatal("a refused architecture must still yield a non-empty placeholder")
	}
}

func TestFIPSInstallOutcomeDetectsEveryFailureShape(t *testing.T) {
	// apk prints its refusal to stdout and the pipeline hides the exit code, so a
	// non-empty output is not a success. These are the strings that mean "the
	// package did not install" on the two package managers.
	failures := []string{
		"ERROR: unable to select packages",
		"sha256 mismatch: got 0000",
		"ERROR: '/tmp/fips.apk': UNTRUSTED signature",
		"Collected errors:\n * opkg_install_cmd: Cannot install package fips.",
		"Not downgrading package fips",
		"solving: constraint failed",
	}
	for _, out := range failures {
		if err := fipsInstallOutcome(out); err == nil {
			t.Fatalf("output %q must be read as a failed install, not a success", out)
		}
	}
}

func TestFIPSInstallOutcomeAcceptsTheRealSuccessLine(t *testing.T) {
	// The verbatim tail of the install that actually ran on gl-mt3000.
	ok := `(1/2) Installing kmod-br-netfilter (6.12.112-r1)
(2/2) Installing fips (0.5.3-r0)
OK: 93.5 MiB in 224 packages`
	if err := fipsInstallOutcome(ok); err != nil {
		t.Fatalf("a real successful install must pass: %v", err)
	}
}

func TestFIPSInstallOutcomeRefusesAnEmptyCapture(t *testing.T) {
	// An empty capture is a transport failure or a command that never ran. It is
	// not evidence of success, and the skill's rule is the same one: a failed
	// read is an error, not empty output.
	if err := fipsInstallOutcome(""); err == nil {
		t.Fatal("an empty capture must not be read as a successful install")
	}
	if err := fipsInstallOutcome("   \n\t "); err == nil {
		t.Fatal("whitespace-only output must not be read as a successful install")
	}
}

func TestFIPSExpectedSHA256IsAPinNotAGuess(t *testing.T) {
	// The pin must be a real 64-hex value. If this ever returns "" the install
	// gate refuses, which is the correct end state -- but the test says so out
	// loud rather than letting a blank pin look like a configured one.
	sum := fipsExpectedSHA256("aarch64_cortex-a53", "apk")
	if sum == "" {
		t.Fatal("no pinned sha256: the fips role cannot install anything, and that must be fixed in source, not worked around at runtime")
	}
	if !isHexSHA256(sum) {
		t.Fatalf("pinned sha256 %q is not 64 hex characters", sum)
	}
}
