package app

import (
	"strings"
	"testing"
)

// These tests pin the architecture gate, because the failure it prevents is
// silent: a router with no fips package for its architecture must fail loudly at
// the step that installs it, not install nothing and report success.

func TestFIPSRoleAssetNameMatchesTheRelease(t *testing.T) {
	// The asset names in the fips v0.5.3 release, verbatim. If the naming scheme
	// changes upstream, this test is the thing that says so — not a 404 at deploy
	// time on a customer's router.
	cases := []struct{ arch, pkgMgr, want string }{
		{"aarch64_cortex-a53", "apk", "fips_v0.5.3_aarch64_cortex-a53.apk"},
		{"aarch64_cortex-a53", "opkg", "fips_v0.5.3_aarch64_cortex-a53.ipk"},
		{"x86_64", "apk", "fips_v0.5.3_x86_64.apk"},
		{"x86_64", "opkg", "fips_v0.5.3_x86_64.ipk"},
	}
	for _, c := range cases {
		got, err := fipsRoleFor(c.arch, c.pkgMgr, "0.5.3")
		if err != nil {
			t.Fatalf("%s/%s: unexpected error: %v", c.arch, c.pkgMgr, err)
		}
		if got.Asset != c.want {
			t.Fatalf("%s/%s: asset = %q, want %q", c.arch, c.pkgMgr, got.Asset, c.want)
		}
		if got.Installer != c.pkgMgr {
			t.Fatalf("%s/%s: installer = %q, want %q", c.arch, c.pkgMgr, got.Installer, c.pkgMgr)
		}
	}
}

func TestFIPSRoleAcceptsVersionWithOrWithoutLeadingV(t *testing.T) {
	// The caller may pass either, and the asset name always carries the tag.
	for _, v := range []string{"0.5.3", "v0.5.3"} {
		got, err := fipsRoleFor("x86_64", "opkg", v)
		if err != nil {
			t.Fatalf("version %q: %v", v, err)
		}
		if got.Asset != "fips_v0.5.3_x86_64.ipk" {
			t.Fatalf("version %q produced %q", v, got.Asset)
		}
	}
}

func TestFIPSRoleRefusesArchitecturesWithNoPackage(t *testing.T) {
	// These are real architectures from arch.go. fips publishes nothing for them,
	// so the role must refuse by name rather than install a wrong-arch binary or
	// nothing at all.
	for _, arch := range []string{"mips_24kc", "mipsel_24kc", "arm_cortex-a7_neon-vfpv4", "aarch64_cortex-a72"} {
		_, err := fipsRoleFor(arch, "opkg", "0.5.3")
		if err == nil {
			t.Fatalf("%s: expected a refusal, got none — a missing package must not look like success", arch)
		}
		if !strings.Contains(err.Error(), arch) {
			t.Fatalf("%s: the error must name the architecture so the operator knows what to turn off: %v", arch, err)
		}
	}
}

func TestFIPSRoleRefusesUnknownPackageManager(t *testing.T) {
	// A third package manager would mean the asset extension is a guess, and a
	// guessed extension is a well-formed URL that 404s.
	if _, err := fipsRoleFor("x86_64", "rpm", "0.5.3"); err == nil {
		t.Fatal("an unknown package manager must be refused, not guessed")
	}
}

func TestFIPSRoleRefusesMissingInputs(t *testing.T) {
	if _, err := fipsRoleFor("x86_64", "opkg", ""); err == nil {
		t.Fatal("no version must be refused")
	}
	if _, err := fipsRoleFor("", "opkg", "0.5.3"); err == nil {
		t.Fatal("no architecture must be refused")
	}
}

func TestFIPSRoleOfferableMatchesTheGate(t *testing.T) {
	// The UI must not offer a role the step would refuse.
	if !fipsRoleOfferable("aarch64_cortex-a53", "apk", "0.5.3") {
		t.Fatal("aarch64 must be offerable")
	}
	if fipsRoleOfferable("mips_24kc", "opkg", "0.5.3") {
		t.Fatal("mips_24kc must not be offerable: there is no package, and offering it sets up a failure at step 6")
	}
}
