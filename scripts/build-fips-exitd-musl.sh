#!/bin/sh
# build-fips-exitd-musl.sh — cross-build fips-exitd for an OpenWrt router.
#
# WHY THIS EXISTS
#
# fips-exitd is the exit daemon: it is the thing that actually sells access. The
# upstream project publishes it only as `-aarch64-unknown-linux-gnu` and
# `-x86_64-unknown-linux-gnu` — glibc. OpenWrt has no glibc at all; its dynamic
# loader is /lib/ld-musl-aarch64.so.1.
#
# The failure is silent in the worst way: the file is present and executable, so
# `ls -l` looks right and a transfer "succeeds". Running it prints
#
#     ash: ./fips-exitd: not found
#
# from a path that demonstrably exists. That is the kernel failing to find the
# ELF interpreter, not a missing file.
#
# Measured on comfast,cf-wr632ax (OpenWrt 25.12.5, aarch64_cortex-a53) on
# 2026-11-30: the -gnu asset gives exactly that, and a static musl build of the
# same commit runs and its control socket answers.
#
# THE LINKER MATTERS, AND THE OBVIOUS CHOICE IS WRONG
#
# Three attempts, two failures, worth recording so nobody repeats them:
#
#   1. CC=aarch64-linux-musl-gcc  -> "linker not found". The cross gcc is not
#      installed and there is no distro package for the musl variant.
#   2. linker=clang               -> the host's GNU ld is invoked and rejects the
#      aarch64 objects: "Relocations in generic ELF (EM: 183) ... file in wrong
#      format". clang compiles fine and only fails at link, so the error points
#      at the objects rather than at the linker choice.
#   3. linker=<toolchain>/rust-lld -> works. rust-lld is already present in every
#      installed Rust toolchain and understands the target without extra setup.
#
# So this script resolves rust-lld rather than assuming a cross gcc exists.
#
# USAGE
#   scripts/build-fips-exitd-musl.sh <fips-exit-checkout> <output-dir> [target]
#
# Output: <output-dir>/fips-exitd, statically linked, stripped.
# Exit 1 with a reason if the toolchain is not usable — never a silent skip.

set -eu

SRC=${1:-}
OUT=${2:-}
TARGET=${3:-aarch64-unknown-linux-musl}

if [ -z "$SRC" ] || [ -z "$OUT" ]; then
    echo "usage: $0 <fips-exit-checkout> <output-dir> [target]" >&2
    exit 2
fi

if [ ! -f "$SRC/Cargo.toml" ]; then
    echo "build-fips-exitd-musl: $SRC has no Cargo.toml — not a fips-exit checkout" >&2
    exit 1
fi

if ! command -v cargo >/dev/null 2>&1; then
    echo "build-fips-exitd-musl: cargo not found. See skill cargo-rustup-toolchain-restore." >&2
    exit 1
fi

if ! rustup target list --installed 2>/dev/null | grep -qx "$TARGET"; then
    echo "build-fips-exitd-musl: rustup target $TARGET is not installed." >&2
    echo "  install it with: rustup target add $TARGET" >&2
    exit 1
fi

# Resolve rust-lld. It ships inside every toolchain under lib/rustlib/<host>/bin/.
# Pick the newest toolchain that has one; the exact version does not matter, the
# target tables do, and rust-lld's aarch64 support has been stable for years.
LLD=""
for cand in $(ls -1d "$HOME"/.rustup/toolchains/*/lib/rustlib/*/bin/rust-lld 2>/dev/null | sort -rV); do
    LLD=$cand
    break
done

if [ -z "$LLD" ]; then
    echo "build-fips-exitd-musl: no rust-lld found under ~/.rustup/toolchains." >&2
    echo "  Without it the link either fails (host ld) or silently produces a" >&2
    echo "  wrong-format binary. Install a toolchain with rustup." >&2
    exit 1
fi

mkdir -p "$OUT"

# rust-lld is invoked by name via a symlink in a scratch dir, so it is picked up
# under the name the linker driver expects without touching the toolchain.
SHIM=$(mktemp -d)
trap 'rm -rf "$SHIM"' EXIT
ln -s "$LLD" "$SHIM/ld.lld"

echo "build-fips-exitd-musl: linker=$LLD"
echo "build-fips-exitd-musl: target=$TARGET"

CARGO_TARGET_AARCH64_UNKNOWN_LINUX_MUSL_LINKER="$SHIM/ld.lld" \
RUSTFLAGS="-C target-feature=+crt-static -C linker=$SHIM/ld.lld" \
    cargo build --release --target "$TARGET" -p fips-exitd --manifest-path "$SRC/Cargo.toml"

BUILT="$SRC/target/$TARGET/release/fips-exitd"
if [ ! -f "$BUILT" ]; then
    echo "build-fips-exitd-musl: build reported success but $BUILT is absent" >&2
    exit 1
fi

cp "$BUILT" "$OUT/fips-exitd"
chmod 0755 "$OUT/fips-exitd"

# PROVE the property instead of trusting the flags. A dynamic section means the
# binary will not start on OpenWrt, and that failure is invisible until someone
# runs it on a router.
if command -v readelf >/dev/null 2>&1; then
    if readelf -d "$OUT/fips-exitd" 2>/dev/null | grep -q 'Dynamic section'; then
        echo "build-fips-exitd-musl: built binary has a dynamic section — it is NOT" >&2
        echo "  statically linked and will not run on OpenWrt (no glibc there)." >&2
        exit 1
    fi
    echo "build-fips-exitd-musl: verified static (no dynamic section)"
else
    echo "build-fips-exitd-musl: readelf absent, static-ness NOT verified" >&2
fi

ls -l "$OUT/fips-exitd"
