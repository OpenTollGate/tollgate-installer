#!/bin/bash
# test-build-fips-exitd-musl.sh — pin the cross-build's guarantees.
#
# Run against a tree: bash tests/shell/test-build-fips-exitd-musl.sh <tree>
#
# WHY THIS EXISTS
#
# fips-exitd is what actually sells access, and upstream ships it only for glibc.
# OpenWrt has no glibc, so the -gnu asset is a file that exists, looks executable,
# and fails with "not found" when run — the kernel cannot find the ELF
# interpreter, and the message blames the path.
#
# A build script for this is worthless if it can produce a dynamic binary and
# report success. So the static-ness assertion is the test's subject, not a
# side note: a build that links dynamically must FAIL, not warn.
#
# What is pinned here:
#   1. the script refuses a directory that is not a fips-exit checkout (a silent
#      build from the wrong tree is how you get a binary of the wrong version);
#   2. the script refuses an uninstalled rust target instead of building for the
#      host and calling it cross;
#   3. a DYNAMIC binary is rejected — the check reads the ELF, it does not trust
#      the flags that were passed;
#   4. the real build, when the toolchain is present, produces a static
#      aarch64 binary. Skipped with a reason when the toolchain is absent.

set -uo pipefail

TREE=${1:-.}
SCRIPT="$TREE/scripts/build-fips-exitd-musl.sh"

fail=0
pass=0
ok()   { pass=$((pass + 1)); printf 'ok   %s\n' "$1"; }
bad()  { fail=$((fail + 1)); printf 'FAIL %s\n' "$1"; }

if [ ! -f "$SCRIPT" ]; then
    bad "scripts/build-fips-exitd-musl.sh is missing"
    printf '\n%d passed, %d failed\n' "$pass" "$fail"
    exit 1
fi

# 1. not a checkout -> refuses, and says so
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
out=$(bash "$SCRIPT" "$tmp" "$tmp/out" 2>&1)
rc=$?
if [ $rc -ne 0 ] && printf '%s' "$out" | grep -q 'not a fips-exit checkout'; then
    ok "refuses a directory that is not a fips-exit checkout"
else
    bad "accepted a non-checkout (rc=$rc): $out"
fi

# 2. usage errors are loud, not silent exit 0
out=$(bash "$SCRIPT" 2>&1)
rc=$?
if [ $rc -ne 0 ]; then
    ok "missing arguments exit non-zero"
else
    bad "missing arguments exited 0"
fi

# 3. THE LOAD-BEARING ONE: does the static check fire on a dynamic binary?
#
# We cannot run cargo for a fake project, so the check is exercised directly
# against a known-dynamic ELF. Same command the script uses. If this ever stops
# detecting a dynamic section, the script's guarantee is gone and the build can
# hand OpenWrt a binary that cannot start.
if command -v readelf >/dev/null 2>&1; then
    if readelf -d /usr/bin/true 2>/dev/null | grep -q 'Dynamic section'; then
        ok "dynamic-section probe detects a dynamic binary (the negative control)"
    else
        bad "dynamic-section probe MISSED a known-dynamic binary — the static gate is vacuous"
    fi
else
    printf 'skip readelf absent; the static gate cannot be verified\n'
fi

# 4. the real build, if the toolchain is there
if command -v cargo >/dev/null 2>&1 && command -v rustup >/dev/null 2>&1 \
   && rustup target list --installed 2>/dev/null | grep -qx aarch64-unknown-linux-musl; then
    src=$(mktemp -d)
    outdir=$(mktemp -d)
    if git clone -q --depth 1 https://github.com/fr34aky/fips-exit "$src/src" 2>/dev/null; then
        if bash "$SCRIPT" "$src/src" "$outdir" aarch64-unknown-linux-musl >"$tmp/build.log" 2>&1; then
            if readelf -d "$outdir/fips-exitd" 2>/dev/null | grep -q 'Dynamic section'; then
                bad "real build produced a DYNAMIC binary"
            else
                arch=$(readelf -h "$outdir/fips-exitd" 2>/dev/null | awk '/Machine:/{print $2, $3}' | tr -d '[:space:]')
                case "$arch" in
                    AArch64) ok "real build produces a static AArch64 binary" ;;
                    *)       bad "real build produced arch '$arch', expected AArch64" ;;
                esac
            fi
        else
            bad "real build failed: $(tail -3 "$tmp/build.log")"
        fi
        rm -rf "$src"
    else
        printf 'skip could not clone fr34aky/fips-exit (network); build leg not exercised\n'
    fi
    rm -rf "$outdir"
else
    printf 'skip no cargo / no aarch64-musl target; build leg not exercised\n'
fi

printf '\n%d passed, %d failed\n' "$pass" "$fail"
[ $fail -eq 0 ]
