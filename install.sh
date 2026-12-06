#!/bin/sh
# Installs the acdm release binary for macOS or Linux.
#
#   curl -fsSL https://raw.githubusercontent.com/Git-on-my-level/agent-condom/main/install.sh | sh
#
# Environment:
#   ACDM_VERSION      release tag to install, e.g. v0.1.0 (default: latest release)
#   ACDM_INSTALL_DIR  destination directory (default: $HOME/.local/bin)
set -eu

REPO="Git-on-my-level/agent-condom"
ONBOARDING_URL="https://github.com/Git-on-my-level/agent-condom/blob/main/docs/onboarding.md"
GO_INSTALL_CMD="go install github.com/Git-on-my-level/agent-condom/cmd/acdm@latest"

usage() {
	cat <<EOF
Usage: install.sh [--help]

Installs acdm (agent-condom) from its GitHub release into a directory on your PATH.
It downloads acdm-<os>-<arch>.tar.gz and SHA256SUMS, verifies the checksum, and
installs the acdm binary. Supported: macOS and Linux, on arm64 and amd64.

Environment:
  ACDM_VERSION       release tag to install, e.g. v0.1.0 (default: latest release)
  ACDM_INSTALL_DIR   install directory (default: \$HOME/.local/bin)
EOF
}

die() {
	printf 'install.sh: %s\n' "$*" >&2
	exit 1
}

case "${1:-}" in
	-h | --help)
		usage
		exit 0
		;;
	"") ;;
	*)
		printf 'install.sh: unknown argument: %s\n\n' "$1" >&2
		usage >&2
		exit 2
		;;
esac

# detect_platform sets OS and ARCH.
detect_platform() {
	case "$(uname -s)" in
		Darwin) OS=darwin ;;
		Linux) OS=linux ;;
		*) die "acdm supports macOS and Linux; this host reports '$(uname -s)'" ;;
	esac
	case "$(uname -m)" in
		arm64 | aarch64) ARCH=arm64 ;;
		x86_64 | amd64) ARCH=amd64 ;;
		*) die "unsupported CPU architecture '$(uname -m)' (acdm ships arm64 and amd64)" ;;
	esac
}

# fetch URL DEST downloads URL to DEST with curl, falling back to wget.
fetch() {
	if command -v curl >/dev/null 2>&1; then
		curl -fsSL -o "$2" "$1"
	elif command -v wget >/dev/null 2>&1; then
		wget -q -O "$2" "$1"
	else
		die "need curl or wget to download acdm"
	fi
}

# sha256_of FILE prints the SHA-256 digest of FILE.
sha256_of() {
	if command -v shasum >/dev/null 2>&1; then
		shasum -a 256 "$1" | awk '{print $1}'
	else
		sha256sum "$1" | awk '{print $1}'
	fi
}

# resolve_tag sets TAG from ACDM_VERSION or the latest GitHub release.
resolve_tag() {
	if [ -n "${ACDM_VERSION:-}" ]; then
		TAG=$ACDM_VERSION
		return
	fi
	latest_json="$TMP/latest.json"
	if ! fetch "https://api.github.com/repos/$REPO/releases/latest" "$latest_json"; then
		die "no published acdm release was found (none exists yet, or GitHub is unreachable).
Build and install from source instead:
  $GO_INSTALL_CMD
or pin a tag that exists with ACDM_VERSION=vX.Y.Z"
	fi
	TAG=$(sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' "$latest_json" | head -n 1)
	[ -n "$TAG" ] || die "could not read the latest release tag from GitHub; set ACDM_VERSION=vX.Y.Z to continue"
}

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

if ! command -v shasum >/dev/null 2>&1 && ! command -v sha256sum >/dev/null 2>&1; then
	die "need shasum or sha256sum to verify the download"
fi

detect_platform
resolve_tag

ASSET="acdm-$OS-$ARCH.tar.gz"
BASE_URL="https://github.com/$REPO/releases/download/$TAG"
DEST=${ACDM_INSTALL_DIR:-$HOME/.local/bin}

printf 'Installing acdm %s (%s-%s) to %s\n' "$TAG" "$OS" "$ARCH" "$DEST"

fetch "$BASE_URL/$ASSET" "$TMP/$ASSET" || die "failed to download $BASE_URL/$ASSET (is $TAG a published release with a build for $OS-$ARCH?)"
fetch "$BASE_URL/SHA256SUMS" "$TMP/SHA256SUMS" || die "failed to download $BASE_URL/SHA256SUMS"

want=$(awk -v f="$ASSET" '{name = $2; sub(/^\*/, "", name); if (name == f) print $1}' "$TMP/SHA256SUMS")
[ -n "$want" ] || die "$ASSET is not listed in SHA256SUMS; refusing to install"
got=$(sha256_of "$TMP/$ASSET")
if [ "$got" != "$want" ]; then
	die "checksum mismatch for $ASSET (expected $want, got $got); refusing to install"
fi

tar -xzf "$TMP/$ASSET" -C "$TMP" acdm || die "$ASSET does not contain an acdm binary"
mkdir -p "$DEST"
install -m 0755 "$TMP/acdm" "$DEST/acdm"

printf 'Installed: %s\n' "$DEST/acdm"
"$DEST/acdm" version || true

case ":$PATH:" in
	*":$DEST:"*) ;;
	*)
		printf '\nNote: %s is not on your PATH. Add it to your shell profile:\n' "$DEST"
		# shellcheck disable=SC2016 # the $PATH in the hint is meant to be literal
		printf '  export PATH="%s:$PATH"\n' "$DEST"
		;;
esac

cat <<EOF

Next steps:
  1. acdm init        # writes node.toml, config.toml and this node's identity
  2. acdm doctor      # checks the setup
  Onboarding guide: $ONBOARDING_URL
EOF
