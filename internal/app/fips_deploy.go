package app

import (
	"fmt"
	"strings"

	"golang.org/x/crypto/ssh"
)

// fipsPinVersion is the fips release this wizard pins. It is a source constant,
// not config: the package is built from a specific tag, its hash is pinned
// against that tag, and letting an operator point the pin at a different version
// would silently break the hash check for a real reason (the bytes differ).
const fipsPinVersion = "0.5.3"

// fipsPinnedSHA256 is the SHA256 of the artifact this repo installs, taken from
// the build's own checksums-openwrt.txt.
//
//	aarch64_cortex-a53.apk  2205c80fc00d4fd9e7dc52334825725a47877ddfd9bde6a3011c3684ed44dc2e
//
// Only the apk for the one architecture we have verified on hardware is pinned.
// The other three assets in that checksum file are NOT pinned here, and the
// install gate refuses an unpinned artifact rather than installing it — so an
// x86_64 or opkg-era deploy fails loudly at the gate instead of trusting a
// hash nobody wrote down.
var fipsPinnedSHA256 = map[string]string{
	"aarch64_cortex-a53/apk": "2205c80fc00d4fd9e7dc52334825725a47877ddfd9bde6a3011c3684ed44dc2e",
}

// stageFIPSArtifact gets the pinned fips package onto the router and returns the
// path it landed at, or an error.
//
// It follows step 6's own transport rather than inventing one: bytes are fetched
// host-side and pushed with sshUploadPipe (`cat > path` over the SSH session).
// That matters for a specific reason recorded in this file — stock OpenWrt's
// BusyBox has no base64 applet, so a router-side base64 decode fails with
// `base64: not found`. A pipe needs no router-side binary at all.
//
// Measured constraint from the bench: a 14.8 MB base64 payload over a serial
// console fails with E2BIG, so even where base64 exists it is the wrong carrier
// for a package this size.
func stageFIPSArtifact(job *Job, client *ssh.Client, remotePath, url string) (string, error) {
	data, _, err := stagedOrLiveBytes(job, "fips package", url)
	if err != nil {
		return "", fmt.Errorf("fetch %s: %w", url, err)
	}
	if len(data) == 0 {
		// A zero-length body is a failed fetch, not an empty package.
		return "", fmt.Errorf("fetch %s: got 0 bytes", url)
	}
	out := sshUploadPipe(client, data, "cat > "+remotePath+" && echo PUSH_OK")
	if !strings.Contains(out, "PUSH_OK") {
		return "", fmt.Errorf("push to %s: no confirmation from the router (%s)", remotePath, firstLine(out))
	}
	job.addLog(fmt.Sprintf("fips package staged: %s (%d bytes)", remotePath, len(data)))
	return remotePath, nil
}

// fipsArtifactURL is where the fips package comes from.
//
// NOTE the honest state of this: fips does not publish release assets for
// v0.5.3, so there is no stable upstream URL to pin. The artifact was built from
// fr34aky/fips at packaging/openwrt-apk/build-apk.sh and its hash is pinned; the
// URL below is the OpenTollGate release bucket, which is where distributing it
// from would put it. Until that host exists, staging fails loudly and the role
// does not install — which is the correct end state rather than installing from
// an unpinned mirror.
func fipsArtifactURL(asset string) string {
	return "https://github.com/OpenTollGate/tollgate-feed/releases/download/fips-v" + fipsPinVersion + "/" + asset
}

// fipsExpectedSHA256 returns the pin for a given architecture and package
// manager, or "" when there is none. The install gate refuses "" — an empty pin
// must never be treated as "no check needed".
//
// It takes the two values explicitly rather than reading a package-level
// variable set earlier in the deploy. A global here would make the answer depend
// on call order, and a test that forgot to set it would see "no pin" for a
// perfectly pinnable router.
func fipsExpectedSHA256(arch, pkgMgr string) string {
	arch = strings.TrimSpace(arch)
	pkgMgr = strings.TrimSpace(pkgMgr)
	return fipsPinnedSHA256[arch+"/"+pkgMgr]
}

// fipsAssetNameOrPlaceholder returns the release asset file name for this
// router, or a non-empty placeholder when the architecture has no package.
//
// The placeholder exists so the staging step never builds a path like "/tmp/"
// (a directory) and then blames the network for the resulting wget failure. On
// a refused architecture the GATE fails first and names the architecture, which
// is the message the operator can act on.
func fipsAssetNameOrPlaceholder(arch, pkgMgr, version string) string {
	if role, err := fipsRoleFor(arch, pkgMgr, version); err == nil {
		return role.Asset
	}
	// No package for this arch. The extension still tells the truth about what
	// would have been fetched, so a log line is readable.
	ext := "ipk"
	if strings.TrimSpace(pkgMgr) == "apk" {
		ext = "apk"
	}
	return "fips-unsupported-" + strings.TrimSpace(arch) + "." + ext
}

// fipsInstallOutcome reads the router's install output and returns an error if
// the package did not install.
//
// This exists because apk prints refusals to STDOUT and the deploy runs it
// through a pipeline, which hides the exit code. So "output is non-empty" means
// nothing: the success case is ALSO non-empty. What distinguishes them is
// whether apk reported completing the transaction.
//
// An empty capture is a separate failure: the command did not run or the
// transport dropped it, and neither is a successful install.
func fipsInstallOutcome(out string) error {
	trimmed := strings.TrimSpace(out)
	if trimmed == "" {
		return fmt.Errorf("fips install: the router returned no output — the command did not run, which is not a success")
	}

	// Refusal signatures, measured on apk (25.12) and opkg (24.10).
	refusals := []string{
		"unable to select packages",
		"constraint failed",
		"UNTRUSTED signature",
		"sha256 mismatch",
		"Cannot install package",
		"Collected errors",
		"Not downgrading",
		"ERROR:",
	}
	lower := strings.ToLower(trimmed)
	for _, r := range refusals {
		if strings.Contains(lower, strings.ToLower(r)) {
			return fmt.Errorf("fips install: the package manager refused — %s", firstMatchingLine(trimmed, r))
		}
	}

	// Positive evidence required. Both eras print a completion line; requiring one
	// is what keeps a truncated capture from passing as success.
	if !strings.Contains(trimmed, "Installing fips") && !strings.Contains(trimmed, "OK:") {
		return fmt.Errorf("fips install: no completion line in the router's output, so the install cannot be confirmed — %s", firstLine(trimmed))
	}
	return nil
}

// firstMatchingLine returns the first line containing needle, for the error
// message. Quoting the router's own words beats paraphrasing them.
func firstMatchingLine(s, needle string) string {
	for _, line := range strings.Split(s, "\n") {
		if strings.Contains(strings.ToLower(line), strings.ToLower(needle)) {
			return strings.TrimSpace(line)
		}
	}
	return strings.TrimSpace(s)
}
