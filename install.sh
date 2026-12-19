#!/bin/sh
main() {
  if ! command -v curl >/dev/null 2>&1; then echo 'onrise installer: curl is required' >&2; return 1; fi
  raw_os=$(uname -s)
  case $raw_os in Linux) os=linux;; Darwin) os=darwin;; *) echo "onrise installer: unsupported OS: $raw_os" >&2; return 1;; esac
  raw_arch=$(uname -m)
  case $raw_arch in x86_64|amd64) arch=amd64;; aarch64|arm64) arch=arm64;; *) echo "onrise installer: unsupported architecture: $raw_arch" >&2; return 1;; esac
  tag=${ONRISE_VERSION:-}
  version=${tag#v}
  archive="onrise_${version}_${os}_${arch}.tar.gz"
  base=${ONRISE_DOWNLOAD_BASE:-https://github.com/onrise-factory/runtime/releases/download}
  install_dir=${ONRISE_INSTALL_DIR:-$HOME/.local/bin}
  tmp=$(mktemp -d) || return 1
  cleanup() { rm -rf "$tmp"; }
  trap 'cleanup' 0
  trap 'exit 1' 1 2 3 15
  if ! curl -fsSL "$base/$tag/$archive" -o "$tmp/$archive" 2>/dev/null; then echo "onrise installer: download failed: $archive" >&2; return 1; fi
  if ! curl -fsSL "$base/$tag/checksums.txt" -o "$tmp/checksums.txt" 2>/dev/null; then echo 'onrise installer: download failed: checksums.txt' >&2; return 1; fi
  if ! mkdir -p "$install_dir" || ! tar -xzf "$tmp/$archive" -C "$install_dir" onrise; then echo "onrise installer: installation failed: $install_dir/onrise" >&2; return 1; fi
  printf 'Installed onrise %s to %s/onrise\n' "$tag" "$install_dir"
}
main "$@"
