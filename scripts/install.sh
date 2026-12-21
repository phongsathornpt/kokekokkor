#!/bin/sh
# Install kokekokkor from GitHub Releases and expose it as both `kokekokkor`
# and `kkkk` (a symlink to the same binary).
set -eu

REPO="phongsathornpt/kokekokkor"
BIN="kokekokkor"
ALIAS="kkkk"
VERSION="${KOKEKOKKOR_VERSION:-}"
INSTALL_DIR="${KOKEKOKKOR_INSTALL_DIR:-${XDG_BIN_HOME:-$HOME/.local/bin}}"

usage() {
	cat <<'EOF'
Install kokekokkor from GitHub Releases.

Usage:
  install.sh [--version <tag>] [--dir <path>]

Options:
  -v, --version <tag>   Release tag to install (default: latest, e.g. v0.0.1)
  -d, --dir <path>      Install directory (default: ~/.local/bin)
  -h, --help            Show this help

Environment:
  KOKEKOKKOR_VERSION      Same as --version
  KOKEKOKKOR_INSTALL_DIR  Same as --dir

Both `kokekokkor` and `kkkk` are installed into the chosen directory.
EOF
}

while [ $# -gt 0 ]; do
	case "$1" in
	-v | --version)
		[ $# -ge 2 ] || {
			echo "error: $1 requires a value" >&2
			exit 2
		}
		VERSION="$2"
		shift 2
		;;
	-d | --dir)
		[ $# -ge 2 ] || {
			echo "error: $1 requires a value" >&2
			exit 2
		}
		INSTALL_DIR="$2"
		shift 2
		;;
	-h | --help)
		usage
		exit 0
		;;
	*)
		echo "error: unknown argument: $1" >&2
		usage >&2
		exit 2
		;;
	esac
done

need() {
	command -v "$1" >/dev/null 2>&1 || {
		echo "error: required command not found: $1" >&2
		exit 1
	}
}

need curl
need tar
need uname

case "$(uname -s)" in
Linux) os="linux" ;;
Darwin) os="darwin" ;;
*)
	echo "error: unsupported OS '$(uname -s)'. Download the Windows zip or build from source." >&2
	exit 1
	;;
esac

case "$(uname -m)" in
x86_64 | amd64) arch="amd64" ;;
arm64 | aarch64) arch="arm64" ;;
*)
	echo "error: unsupported architecture '$(uname -m)'" >&2
	exit 1
	;;
esac

if [ -z "$VERSION" ]; then
	VERSION="$(curl -fsSL "https://api.github.com/repos/${REPO}/releases/latest" |
		sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1)"
	if [ -z "$VERSION" ]; then
		echo "error: could not resolve the latest release tag" >&2
		exit 1
	fi
fi

tag="$VERSION"
case "$tag" in
v*) ;;
*) tag="v${tag}" ;;
esac
ver="${tag#v}"
asset="${BIN}_${ver}_${os}_${arch}.tar.gz"
base_url="https://github.com/${REPO}/releases/download/${tag}"

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT INT TERM

echo "Downloading ${asset} (${tag})..."
curl -fsSL --retry 3 -o "${tmp}/${asset}" "${base_url}/${asset}"

# Verify against the release checksums when the file is available and a SHA-256
# tool exists on the host.
if curl -fsSL --retry 3 -o "${tmp}/checksums.txt" "${base_url}/checksums.txt" 2>/dev/null; then
	want="$(awk -v f="$asset" '$2 == f { print $1; exit }' "${tmp}/checksums.txt")"
	if [ -n "$want" ]; then
		got=""
		if command -v sha256sum >/dev/null 2>&1; then
			got="$(sha256sum "${tmp}/${asset}" | awk '{print $1}')"
		elif command -v shasum >/dev/null 2>&1; then
			got="$(shasum -a 256 "${tmp}/${asset}" | awk '{print $1}')"
		fi
		if [ -n "$got" ] && [ "$got" != "$want" ]; then
			echo "error: checksum mismatch for ${asset}" >&2
			exit 1
		fi
	fi
fi

tar -xzf "${tmp}/${asset}" -C "$tmp"

bin_path="${tmp}/${BIN}"
if [ ! -f "$bin_path" ]; then
	bin_path="$(find "$tmp" -type f -name "$BIN" | head -n 1)"
fi
if [ -z "$bin_path" ] || [ ! -f "$bin_path" ]; then
	echo "error: ${BIN} binary not found in ${asset}" >&2
	exit 1
fi

mkdir -p "$INSTALL_DIR"
if command -v install >/dev/null 2>&1; then
	install -m 0755 "$bin_path" "${INSTALL_DIR}/${BIN}"
else
	cp "$bin_path" "${INSTALL_DIR}/${BIN}"
	chmod 0755 "${INSTALL_DIR}/${BIN}"
fi
ln -sf "$BIN" "${INSTALL_DIR}/${ALIAS}"

echo "installed: ${INSTALL_DIR}/${BIN}"
echo "linked:    ${INSTALL_DIR}/${ALIAS} -> ${BIN}"
"${INSTALL_DIR}/${BIN}" version

case ":${PATH}:" in
*":${INSTALL_DIR}:"*) ;;
*)
	echo
	echo "${INSTALL_DIR} is not on your PATH. Add it to your shell profile:"
	echo "  export PATH=\"${INSTALL_DIR}:\$PATH\""
	;;
esac
