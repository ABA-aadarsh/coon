#!/bin/sh
# Install the latest (or a specific) coon release on Linux or macOS.
#
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/ABA-aadarsh/coon/main/scripts/install.sh | sh
#   curl -fsSL ... | sh -s -- 1.1.0
#
# Environment:
#   COON_INSTALL_DIR  installation directory (default: $HOME/.local/bin)
#   COON_VERSION      version to install when no positional version is given
#   COON_SKIP_GPG=1   skip GPG signature verification (checksum-only, not recommended)
set -eu

REPO="ABA-aadarsh/coon"
INSTALL_DIR="${COON_INSTALL_DIR:-$HOME/.local/bin}"
PUBLIC_KEY_URL="https://raw.githubusercontent.com/${REPO}/main/cli/internal/update/release-key.asc"

if [ "$#" -gt 0 ]; then
  VERSION="$1"
else
  VERSION="${COON_VERSION:-latest}"
fi

die() {
  printf 'error: %s\n' "$*" >&2
  exit 1
}

download() {
  url="$1"
  out="$2"
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL -H "User-Agent: coon-install" -o "$out" "$url"
  elif command -v wget >/dev/null 2>&1; then
    wget -q -O "$out" "$url"
  else
    die "curl or wget is required to download coon"
  fi
}

# Already installed? Point at the self-updater instead of silently replacing.
if existing="$(command -v coon 2>/dev/null)" && [ -n "$existing" ]; then
  printf "coon is already installed at %s\n" "$existing"
  printf "Run 'coon update' to upgrade it.\n"
  exit 0
fi
if [ -e "$INSTALL_DIR/coon" ]; then
  printf "coon is already installed at %s\n" "$INSTALL_DIR/coon"
  printf "Run 'coon update' to upgrade it.\n"
  exit 0
fi

case "$(uname -s)" in
  Linux) os="linux" ;;
  Darwin) os="darwin" ;;
  *) die "unsupported operating system: $(uname -s) (supported: Linux, macOS)" ;;
esac
case "$(uname -m)" in
  x86_64 | amd64) arch="amd64" ;;
  arm64 | aarch64) arch="arm64" ;;
  *) die "unsupported architecture: $(uname -m) (supported: amd64, arm64)" ;;
esac
asset="coon-${os}-${arch}"

skip_gpg=0
if [ "${COON_SKIP_GPG:-}" = "1" ]; then
  skip_gpg=1
fi

if [ "$skip_gpg" = "0" ] && ! command -v gpg >/dev/null 2>&1; then
  die "gpg is required to verify the release signature; install gnupg or set COON_SKIP_GPG=1 to skip signature verification (not recommended; checksum only)"
fi

if command -v sha256sum >/dev/null 2>&1; then
  sha256_cmd="sha256sum"
elif command -v shasum >/dev/null 2>&1; then
  sha256_cmd="shasum -a 256"
else
  die "sha256sum or shasum is required to verify the download"
fi

tmp="$(mktemp -d)"
install_tmp=""
cleanup() {
  rm -rf "$tmp"
  if [ -n "$install_tmp" ]; then
    rm -f "$install_tmp"
  fi
}
trap cleanup EXIT HUP INT TERM

if [ "$VERSION" = "latest" ]; then
  download "https://api.github.com/repos/${REPO}/releases/latest" "$tmp/release.json"
  tag="$(sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$tmp/release.json" | head -n 1)"
  [ -n "$tag" ] || die "could not determine the latest release tag from GitHub"
else
  case "$VERSION" in
    v*) tag="$VERSION" ;;
    *) tag="v$VERSION" ;;
  esac
fi

base_url="https://github.com/${REPO}/releases/download/${tag}"
printf "downloading coon %s (%s)...\n" "$tag" "$asset"
download "${base_url}/${asset}" "$tmp/${asset}" || die "failed to download ${asset} for release ${tag}"
download "${base_url}/checksums.txt" "$tmp/checksums.txt" || die "failed to download checksums.txt for release ${tag}"
if [ "$skip_gpg" = "0" ]; then
  download "${base_url}/${asset}.asc" "$tmp/${asset}.asc" || die "failed to download the signature for ${asset}"
  download "$PUBLIC_KEY_URL" "$tmp/release-key.asc" || die "failed to download the release public key"
else
  printf 'warning: COON_SKIP_GPG=1 — skipping GPG signature verification; checksum only\n' >&2
fi

expected="$(awk -v f="$asset" '{
  name=$2
  sub(/^\*/, "", name)
  if (name == f) { print tolower($1); exit }
}' "$tmp/checksums.txt")"
[ -n "$expected" ] || die "checksums.txt has no entry for ${asset}"

# shellcheck disable=SC2086
actual="$($sha256_cmd "$tmp/${asset}" | awk '{ print tolower($1) }')"
if [ "$actual" != "$expected" ]; then
  die "checksum mismatch for ${asset}: got ${actual}, want ${expected}"
fi

if [ "$skip_gpg" = "0" ]; then
  gnupg_home="$tmp/gnupg"
  mkdir -p "$gnupg_home"
  chmod 700 "$gnupg_home"
  if ! gpg --batch --quiet --homedir "$gnupg_home" --import "$tmp/release-key.asc" >/dev/null 2>&1; then
    die "failed to import the release public key (is the pinned key configured?)"
  fi
  if ! gpg --batch --quiet --homedir "$gnupg_home" --verify "$tmp/${asset}.asc" "$tmp/${asset}" >/dev/null 2>&1; then
    die "GPG signature verification failed for ${asset}"
  fi
fi

mkdir -p "$INSTALL_DIR"
target="$INSTALL_DIR/coon"
install_tmp="${target}.install.$$"
cp "$tmp/${asset}" "$install_tmp"
chmod 755 "$install_tmp"
mv -f "$install_tmp" "$target"
install_tmp=""

printf "installed coon %s to %s\n" "$tag" "$target"

case ":${PATH:-}:" in
  *":$INSTALL_DIR:"*)
    printf "run: coon version\n"
    ;;
  *)
    printf "\n%s is not on your PATH. Add it, for example:\n" "$INSTALL_DIR"
    printf "  echo 'export PATH=\"%s:\$PATH\"' >> ~/.profile\n" "$INSTALL_DIR"
    printf "Then open a new shell and run: coon version\n"
    ;;
esac
