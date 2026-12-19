#!/bin/sh
set -eu
root=$(cd -- "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
server_pid=
cleanup() { if [ -n "$server_pid" ]; then kill "$server_pid" 2>/dev/null || :; wait "$server_pid" 2>/dev/null || :; fi; rm -rf "$work"; }
trap cleanup 0
trap 'exit 1' 1 2 3 15
mkdir -p "$work/www/releases/download" "$work/bin" "$work/home"
cat > "$work/bin/uname" <<'STUB'
#!/bin/sh
case $1 in -s) printf '%s\n' "$TEST_OS";; -m) printf '%s\n' "$TEST_ARCH";; esac
STUB
chmod +x "$work/bin/uname"
PATH="$work/bin:$PATH"
export PATH
HOME="$work/home"
export HOME
ONRISE_DOWNLOAD_BASE=http://127.0.0.1:18742/releases/download
export ONRISE_DOWNLOAD_BASE
python3 -m http.server 18742 --bind 127.0.0.1 --directory "$work/www" >"$work/server.log" 2>&1 &
server_pid=$!
tries=0
until curl -fsS -o /dev/null http://127.0.0.1:18742/ 2>/dev/null; do
  if ! kill -0 "$server_pid" 2>/dev/null; then echo 'local test server unavailable (port 18742 occupied?)' >&2; exit 1; fi
  tries=$((tries + 1))
  if [ "$tries" -ge 20 ]; then echo 'local test server unavailable (port 18742 occupied?)' >&2; exit 1; fi
  sleep 0.1
done
make_release() {
  tag=$1 os=$2 arch=$3 marker=$4
  dir="$work/www/releases/download/$tag"
  mkdir -p "$dir" "$work/package"
  printf '#!/bin/sh\necho %s\n' "$marker" > "$work/package/onrise"
  chmod +x "$work/package/onrise"
  name="onrise_${tag#v}_${os}_${arch}.tar.gz"
  tar -czf "$dir/$name" -C "$work/package" onrise
  (cd "$dir" && sha256sum onrise_*.tar.gz > checksums.txt)
}
assert_contains() { case $1 in *"$2"*) :;; *) printf 'expected <%s> in <%s>\n' "$2" "$1" >&2; exit 1;; esac; }
test_pinned_install_and_platform_mapping() {
  for pair in 'Linux x86_64 linux amd64' 'Linux aarch64 linux arm64' 'Darwin amd64 darwin amd64' 'Darwin arm64 darwin arm64'; do
    # Intentional splitting of fixed platform tuples.
    # shellcheck disable=SC2086
    # shellcheck disable=SC2086
  set -- $pair
    TEST_OS=$1 TEST_ARCH=$2 ONRISE_VERSION=v1.2.3 ONRISE_INSTALL_DIR="$work/install-$3-$4" \
      sh "$root/install.sh" > "$work/out" 2> "$work/err"
    assert_contains "$(cat "$work/out")" 'Installed onrise v1.2.3'
    test "$("$work/install-$3-$4/onrise")" = "marker-$3-$4"
  done
  echo 'PASS test_pinned_install_and_platform_mapping'
}
test_unsupported_platform() {
  for pair in 'Plan9 x86_64 unsupported OS: Plan9' 'Linux mips unsupported architecture: mips'; do
    # Intentional splitting of fixed platform tuples.
    # shellcheck disable=SC2086
    # shellcheck disable=SC2086
  set -- $pair
    if TEST_OS=$1 TEST_ARCH=$2 ONRISE_VERSION=v1.2.3 ONRISE_INSTALL_DIR="$work/bad" sh "$root/install.sh" > "$work/out" 2> "$work/err"; then
      echo 'unsupported platform succeeded' >&2; exit 1
    fi
    assert_contains "$(cat "$work/err")" "$3 $4 $5"
  done
  echo 'PASS test_unsupported_platform'
}
test_main_is_last_line() { test "$(tail -n 1 "$root/install.sh")" = 'main "$@"'; echo 'PASS test_main_is_last_line'; }
test_tampered_checksum_leaves_no_install() {
  make_release v1.2.3 linux amd64 tampered
  printf '%064d  %s\n' 0 onrise_1.2.3_linux_amd64.tar.gz > "$work/www/releases/download/v1.2.3/checksums.txt"
  mkdir -p "$work/tmp"
  if TEST_OS=Linux TEST_ARCH=x86_64 TMPDIR="$work/tmp" ONRISE_VERSION=v1.2.3 ONRISE_INSTALL_DIR="$work/mismatch" sh "$root/install.sh" > "$work/out" 2> "$work/err"; then
    echo 'tampered archive installed' >&2; exit 1
  fi
  test "$(cat "$work/err")" = 'onrise installer: checksum mismatch: onrise_1.2.3_linux_amd64.tar.gz'
  test ! -e "$work/mismatch"
  test -z "$(ls -A "$work/tmp")"
  test ! -s "$work/out"
  echo 'PASS test_tampered_checksum_leaves_no_install'
}
test_install_dir_and_path_hint() {
  make_release v1.2.3 linux amd64 first
  printf 'profile\n' > "$HOME/.profile"
  TEST_OS=Linux TEST_ARCH=x86_64 ONRISE_VERSION=v1.2.3 ONRISE_INSTALL_DIR="$work/newbin" sh "$root/install.sh" > "$work/out" 2> "$work/err"
  test "$(sed -n '2p' "$work/out")" = "export PATH=\"$work/newbin:\$PATH\""
  test "$(cat "$HOME/.profile")" = profile
  test ! -e "$HOME/.bashrc" && test ! -e "$HOME/.zshrc"
  test ! -s "$work/err"
  echo 'PASS test_install_dir_and_path_hint'
}
test_install_failure_single_stderr_line() {
  if [ "$(id -u)" -eq 0 ]; then echo 'SKIP test_install_failure_single_stderr_line (root bypasses directory permissions)'; return; fi
  make_release v1.2.3 linux amd64 first
  parent="$work/readonly"
  target="$parent/sub"
  mkdir -p "$parent"
  chmod 500 "$parent"
  if TEST_OS=Linux TEST_ARCH=x86_64 ONRISE_VERSION=v1.2.3 ONRISE_INSTALL_DIR="$target" sh "$root/install.sh" > "$work/out" 2> "$work/err"; then
    echo 'install into read-only parent succeeded' >&2; exit 1
  fi
  expected="onrise installer: installation failed: $target/onrise"
  if [ "$(cat "$work/err")" != "$expected" ] || [ "$(wc -l < "$work/err")" -ne 1 ]; then
    printf 'expected one stderr line: %s\nactual stderr:\n' "$expected" >&2
    cat "$work/err" >&2
    exit 1
  fi
  test ! -e "$target/onrise"
  test ! -e "$target"
  test -z "$(find "$parent" -mindepth 1 -print)"
  test ! -s "$work/out"
  echo 'PASS test_install_failure_single_stderr_line'
}
test_upgrade_replaces_binary() {
  make_release v2.0.0 linux amd64 second
  TEST_OS=Linux TEST_ARCH=x86_64 ONRISE_VERSION=v2.0.0 ONRISE_INSTALL_DIR="$work/newbin" sh "$root/install.sh" > "$work/out" 2> "$work/err"
  test "$("$work/newbin/onrise")" = second
  echo 'PASS test_upgrade_replaces_binary'
}
for pair in 'linux amd64' 'linux arm64' 'darwin amd64' 'darwin arm64'; do
  # shellcheck disable=SC2086
  set -- $pair
  make_release v1.2.3 "$1" "$2" "marker-$1-$2"
done
test_pinned_install_and_platform_mapping
test_unsupported_platform
test_main_is_last_line
test_tampered_checksum_leaves_no_install
test_install_dir_and_path_hint
test_upgrade_replaces_binary
test_install_failure_single_stderr_line
