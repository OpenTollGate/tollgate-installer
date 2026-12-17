package app

import (
	"fmt"
	"strings"
)

// fipsInstallCommand builds the shell command that installs the fips package on
// a router, or refuses.
//
// This is the step where the architecture gate stops being advice and becomes an
// action, so two things are deliberate:
//
//  1. It calls fipsRoleFor itself rather than trusting a caller to have done so.
//     A gate only the caller consults is a gate the next caller forgets.
//  2. The expected checksum must be non-empty and is embedded in the command, so
//     the DEVICE re-verifies the artifact before installing it. `--allow-untrusted`
//     is only defensible when the bytes are pinned: without a pin it means
//     "install whatever arrived", and without an on-device check it means
//     "trust the transport".
//
// The package is not signed by a key an OpenWrt router trusts — fips ships the
// .apk/.ipk from its own CI and the artifact here is built from
// packaging/openwrt-apk/build-apk.sh. A SHA256 pinned in this repo replaces the
// signature as the integrity check; it does not replace provenance, which the
// caller must record.
func fipsInstallCommand(arch, pkgMgr, version, localPath, wantSHA256 string) (string, error) {
	role, err := fipsRoleFor(arch, pkgMgr, version)
	if err != nil {
		// Refuse here, with an empty command, so a caller that ignores the
		// error still has nothing to run.
		return "", err
	}
	localPath = strings.TrimSpace(localPath)
	if localPath == "" {
		return "", fmt.Errorf("fips install: no staged package path")
	}
	want := strings.ToLower(strings.TrimSpace(wantSHA256))
	if want == "" {
		return "", fmt.Errorf("fips install: no expected sha256 for %s — an unpinned install would make --allow-untrusted mean \"install whatever arrived\"", role.Asset)
	}
	if !isHexSHA256(want) {
		return "", fmt.Errorf("fips install: expected sha256 %q is not 64 hex characters", wantSHA256)
	}

	// Verify first, install only on success, and do it in ONE command so there is
	// no window where the hash passed and something else was installed.
	verify := fmt.Sprintf(`sum=$(sha256sum %s | cut -d' ' -f1); [ "$sum" = %s ] || { echo "sha256 mismatch: got $sum"; exit 1; }`,
		shellQuoteSingle(localPath), shellQuoteSingle(want))

	var install string
	switch role.Installer {
	case "apk":
		// apk needs --allow-untrusted because the package carries no signature
		// the router trusts. The pin above is what makes that acceptable.
		install = fmt.Sprintf("apk add --allow-untrusted %s", shellQuoteSingle(localPath))
	case "opkg":
		// opkg has no --allow-untrusted equivalent; inventing one produces a
		// command that fails at the worst possible moment.
		install = fmt.Sprintf("opkg install %s", shellQuoteSingle(localPath))
	default:
		return "", fmt.Errorf("fips install: unknown installer %q", role.Installer)
	}

	return verify + " && " + install, nil
}

// fipsChecksumMatches compares an on-device sha256 reading against the pinned
// value. A mismatch is an error, not a warning: installing bytes that are not
// the pinned artifact is the whole failure class this role exists to prevent.
//
// An empty or short read is a FAILED READ, not a mismatch, and is refused for
// the same reason — "the hash command printed nothing" must never be treated as
// agreement.
func fipsChecksumMatches(got, want string) error {
	g := strings.ToLower(strings.TrimSpace(got))
	w := strings.ToLower(strings.TrimSpace(want))
	if len(g) != 64 || !isHexSHA256(g) {
		return fmt.Errorf("fips install: on-device sha256 %q is not a 64-hex reading — the check did not run, which is not a pass", got)
	}
	if g != w {
		return fmt.Errorf("fips install: sha256 mismatch — on-device %s, pinned %s; refusing to install bytes that are not the pinned artifact", g, w)
	}
	return nil
}

// isHexSHA256 reports whether s is exactly 64 lowercase hex characters.
func isHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
