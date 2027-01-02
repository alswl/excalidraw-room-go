#!/bin/sh
# Install the released native CLI for macOS or Linux on amd64 or arm64.
# Optional overrides: EXCALIDRAW_CLI_VERSION and EXCALIDRAW_CLI_INSTALL_DIR.
set -eu

repo=https://github.com/alswl/excalidraw-room-go
binary=excalidraw-cli

die() {
    printf 'Error: %s\n' "$*" >&2
    exit 1
}

os=$(uname -s)
case "$os" in
    Darwin) os=darwin ;;
    Linux) os=linux ;;
    *) die "Unsupported OS: $os. Use macOS or Linux." ;;
esac

arch=$(uname -m)
case "$arch" in
    x86_64|amd64) arch=amd64 ;;
    aarch64|arm64) arch=arm64 ;;
    *) die "Unsupported architecture: $arch. Use amd64 or arm64." ;;
esac

version=${EXCALIDRAW_CLI_VERSION:-}
if [ -z "$version" ]; then
    latest=$(curl -fsSL -o /dev/null -w '%{url_effective}' "$repo/releases/latest") ||
        die "Could not find the latest stable release. Set EXCALIDRAW_CLI_VERSION to a release tag."
    prefix="$repo/releases/tag/"
    case "$latest" in
        "$prefix"*) version=${latest#"$prefix"} ;;
        *) die "Could not resolve a stable release tag from $latest." ;;
    esac
fi
case "$version" in
    *[!a-zA-Z0-9.+-]*) die "Invalid release tag: $version." ;;
    v[0-9]*) ;;
    *) die "Invalid release tag: $version. Expected a tag such as v0.2.0." ;;
esac

download_dir=$(mktemp -d "${TMPDIR:-/tmp}/excalidraw-cli.XXXXXX") ||
    die "Could not create a temporary download directory."
stage_dir=
cleanup() {
    rm -rf "$download_dir"
    if [ -n "$stage_dir" ]; then
        rm -rf "$stage_dir"
    fi
}
trap cleanup 0
trap 'exit 1' HUP INT TERM

asset="$binary-$version-$os-$arch.tar.gz"
release="$repo/releases/download/$version"
curl -fsSL "$release/checksums.txt" -o "$download_dir/checksums.txt" ||
    die "Could not download checksums.txt for $version."
expected=$(LC_ALL=C awk -v asset="$asset" '
    $2 == asset { count++; digest = $1 }
    END {
        if (count != 1 || length(digest) != 64 || digest ~ /[^0-9a-fA-F]/) exit 1
        print tolower(digest)
    }
' "$download_dir/checksums.txt") ||
    die "Expected exactly one valid SHA-256 entry for $asset."

archive="$download_dir/$asset"
curl -fsSL "$release/$asset" -o "$archive" ||
    die "Could not download $asset."
if command -v sha256sum >/dev/null 2>&1; then
    digest=$(sha256sum < "$archive") || die "Could not hash $asset."
elif command -v shasum >/dev/null 2>&1; then
    digest=$(shasum -a 256 < "$archive") || die "Could not hash $asset."
else
    die "SHA-256 verification requires sha256sum or shasum."
fi
[ "${digest%% *}" = "$expected" ] || die "SHA-256 checksum mismatch for $asset."

install_dir=${EXCALIDRAW_CLI_INSTALL_DIR:-${XDG_BIN_HOME:-${HOME:?Set HOME or EXCALIDRAW_CLI_INSTALL_DIR}/.local/bin}}
case "$install_dir" in
    /*) ;;
    *) install_dir="$PWD/$install_dir" ;;
esac
mkdir -p "$install_dir" || die "Could not create $install_dir."
target="$install_dir/$binary"
[ ! -d "$target" ] || die "The install path is a directory: $target."
# Stage on the target filesystem so publication is a single rename.
stage_dir=$(mktemp -d "$install_dir/.$binary.XXXXXX") ||
    die "Could not stage the executable in $install_dir."
tar -xOzf "$archive" "$binary" > "$stage_dir/$binary" ||
    die "Could not extract $binary from $asset."
[ -s "$stage_dir/$binary" ] || die "$asset contains an empty executable."
chmod 0755 "$stage_dir/$binary" || die "Could not make the staged file executable."
mv -f "$stage_dir/$binary" "$target" || die "Could not replace $target."

printf 'Installed %s %s to %s\n' "$binary" "$version" "$target"
