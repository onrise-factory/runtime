#!/bin/sh
fail() { printf 'onrise installer: %s\n' "$1" >&2; return 1; }
cleanup() { rm -rf "$tmp"; if [ -n "${staged:-}" ]; then rm -f "$staged"; fi; }
main() {
  command -v curl >/dev/null 2>&1 || { fail 'curl is required'; return 1; }
  raw_os=$(uname -s)
  case $raw_os in Linux) os=linux;; Darwin) os=darwin;; *) fail "unsupported OS: $raw_os"; return 1;; esac
  raw_arch=$(uname -m)
  case $raw_arch in x86_64|amd64) arch=amd64;; aarch64|arm64) arch=arm64;; *) fail "unsupported architecture: $raw_arch"; return 1;; esac
  tag=${ONRISE_VERSION:-}
  if [ -z "$tag" ]; then
    latest=$(curl -fsSL -o /dev/null -w '%{url_effective}' https://github.com/onrise-factory/runtime/releases/latest 2>/dev/null) || { fail 'could not resolve latest release'; return 1; }
    case $latest in https://github.com/onrise-factory/runtime/releases/tag/*) tag=${latest##*/};; *) fail 'could not resolve latest release'; return 1;; esac
  fi
  version=${tag#v}
  case $version in ''|[!a-zA-Z0-9]*|*[!a-zA-Z0-9._-]*) fail "invalid release tag: $tag"; return 1;; esac
  archive="onrise_${version}_${os}_${arch}.tar.gz"
  base=${ONRISE_DOWNLOAD_BASE:-https://github.com/onrise-factory/runtime/releases/download}
  install_dir=${ONRISE_INSTALL_DIR:-$HOME/.local/bin}
  tmp=$(mktemp -d 2>/dev/null) || { fail "installation failed: $install_dir/onrise"; return 1; }
  staged=
  trap 'cleanup' 0
  trap 'exit 1' 1 2 3 15
  curl -fsSL "$base/$tag/$archive" -o "$tmp/$archive" 2>/dev/null || { fail "download failed: $archive"; return 1; }
  curl -fsSL "$base/$tag/checksums.txt" -o "$tmp/checksums.txt" 2>/dev/null || { fail 'download failed: checksums.txt'; return 1; }
  expected=$(awk -v name="$archive" '$2 == name { if ($1 !~ /^[0-9a-fA-F]+$/ || length($1) != 64 || found) bad=1; found++; hash=$1 } END { if (found == 1 && !bad) print hash }' "$tmp/checksums.txt")
  [ -n "$expected" ] || { fail "checksum entry missing or invalid: $archive"; return 1; }
  if command -v sha256sum >/dev/null 2>&1; then actual=$(sha256sum "$tmp/$archive" | awk '{print $1}')
  elif command -v shasum >/dev/null 2>&1; then actual=$(shasum -a 256 "$tmp/$archive" | awk '{print $1}')
  else fail 'sha256sum or shasum is required'; return 1; fi
  [ "$actual" = "$expected" ] || { fail "checksum mismatch: $archive"; return 1; }
  mkdir -p "$tmp/extract" 2>/dev/null && tar -xzf "$tmp/$archive" -C "$tmp/extract" onrise 2>/dev/null && [ -f "$tmp/extract/onrise" ] || { fail "installation failed: $install_dir/onrise"; return 1; }
  mkdir -p "$install_dir" 2>/dev/null || { fail "installation failed: $install_dir/onrise"; return 1; }
  staged=$(mktemp "$install_dir/.onrise.XXXXXX" 2>/dev/null) || { fail "installation failed: $install_dir/onrise"; return 1; }
  if ! cp "$tmp/extract/onrise" "$staged" 2>/dev/null || ! chmod +x "$staged" 2>/dev/null || ! mv -f "$staged" "$install_dir/onrise" 2>/dev/null; then
    fail "installation failed: $install_dir/onrise"; return 1
  fi
  staged=
  printf 'Installed onrise %s to %s/onrise\n' "$tag" "$install_dir"
  case :$PATH: in *:"$install_dir":*) :;; *)
    escaped=$(printf '%s' "$install_dir" | sed 's/[\\"`$]/\\\\&/g')
    # shellcheck disable=SC2016
    printf 'export PATH="%s:$PATH"\n' "$escaped"
  ;; esac
}
main "$@"
