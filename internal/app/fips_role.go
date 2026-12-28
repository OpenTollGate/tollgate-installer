package app

import (
	"fmt"
	"strings"
)

// fipsRole describes whether the optional FIPS role can be installed on a router
// with the given architecture and package manager.
//
// It exists as a single function because the answer is not "yes" or "no": the
// fips project publishes OpenWrt packages for a SUBSET of the architectures this
// wizard supports. As of fips v0.5.3 that subset is aarch64_cortex-a53 and
// x86_64, in both the .ipk (opkg) and .apk (apk) eras. A router on mips_24kc,
// mipsel_24kc or arm_cortex-a7 has no fips package at all.
//
// The failure that matters here is the silent one. Installing nothing and
// reporting success leaves an operator believing their gate speaks FIPS when it
// does not; installing a wrong-arch binary produces "won't execute", which is the
// exact class of bug arch.go was written to remove for tollgate-wrt. So this
// returns an error naming the architecture rather than an empty string, and the
// caller must surface it as a failed step.
type fipsRole struct {
	// Asset is the release asset file name to fetch.
	Asset string
	// Installer is the command that installs it: "opkg" or "apk".
	Installer string
}

// fipsRoleFor reports how to install fips on this router, or an error explaining
// why it cannot be done.
//
// pkgMgr is the router's package manager as the deploy already probes it
// ("apk" when `command -v apk` answers, "opkg" otherwise), because the eras
// differ in package format: 25.12/apk takes .apk, ≤24.10/opkg takes .ipk.
func fipsRoleFor(arch, pkgMgr, version string) (fipsRole, error) {
	arch = strings.TrimSpace(arch)
	pkgMgr = strings.TrimSpace(pkgMgr)
	version = strings.TrimSpace(version)
	if version == "" {
		return fipsRole{}, fmt.Errorf("fips role: no version to install")
	}
	if arch == "" {
		return fipsRole{}, fmt.Errorf("fips role: router architecture is unknown")
	}

	// The published set. Keep this a literal list on purpose: it is a fact about
	// someone else's release, and a glob at runtime cannot discover it. When fips
	// adds an architecture, this list grows and a test says which one appeared.
	supported := map[string]bool{
		"aarch64_cortex-a53": true,
		"x86_64":             true,
	}
	if !supported[arch] {
		return fipsRole{}, fmt.Errorf(
			"fips role: no fips package is published for %s (fips %s ships aarch64_cortex-a53 and x86_64 only) — turn the FIPS role off for this router",
			arch, version)
	}

	var ext, installer string
	switch pkgMgr {
	case "apk":
		ext, installer = "apk", "apk"
	case "opkg":
		ext, installer = "ipk", "opkg"
	default:
		return fipsRole{}, fmt.Errorf("fips role: unknown package manager %q (expected apk or opkg)", pkgMgr)
	}

	// The naming matches the release: fips_v0.5.3_aarch64_cortex-a53.apk. The
	// leading "v" is part of the asset name but never part of the version the
	// caller passes, so it is added here rather than trusted from outside.
	tag := version
	if !strings.HasPrefix(tag, "v") {
		tag = "v" + tag
	}
	return fipsRole{
		Asset:     fmt.Sprintf("fips_%s_%s.%s", tag, arch, ext),
		Installer: installer,
	}, nil
}

// fipsRoleOfferable reports whether the FIPS role should be offered to an
// operator at all, so the UI can disable the control instead of letting them pick
// an option that will fail at step 6.
func fipsRoleOfferable(arch, pkgMgr, version string) bool {
	_, err := fipsRoleFor(arch, pkgMgr, version)
	return err == nil
}
