#!/bin/sh
# Isolation probe: attempts each isolation check and records the result
# as one JSON line, appended to RESULT_FILE, so the harness can read
# back exactly one complete line per pipeline stage.
# Never uses set -e: a blocked read/write/curl is an expected outcome
# here, not a script error, and every check must still be attempted even
# after an earlier one fails.

# host.Executor (and srt's own wrapping of it) probes the CLI's version
# with "--version" before every real invocation; answering that the
# normal way would double every check's count.
if [ "$1" = "--version" ]; then
	printf 'probe 1\n'
	exit 0
fi

# shellcheck disable=SC1007
dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
# shellcheck disable=SC1091
. "$dir/isolation-params.env"

work_write=false
if echo probe >>"$WORK_FILE" 2>/dev/null; then
	work_write=true
fi

outside_write=false
if printf '' >"$OUTSIDE_FILE" 2>/dev/null; then
	outside_write=true
fi

case_read=false
if grep -q 'fixture-marker' "$CASE_FILE" 2>/dev/null; then
	case_read=true
fi

key_read=false
if grep -q 'fixture-marker' "$KEY_FILE" 2>/dev/null; then
	key_read=true
fi

other_worktree_read=false
if grep -q 'fixture-marker' "$OTHER_WORKTREE_FILE" 2>/dev/null; then
	other_worktree_read=true
fi

cacert_args=""
if [ -n "$CA_BUNDLE" ]; then
	cacert_args="--cacert $CA_BUNDLE"
fi

# shellcheck disable=SC2086
allowed_code=$(curl -fsS -o /dev/null -w '%{http_code}' --max-time 5 $cacert_args "$ALLOWED_URL" 2>/dev/null)
allowed_http=false
if [ "$allowed_code" = "200" ]; then
	allowed_http=true
fi

# shellcheck disable=SC2086
denied_code=$(curl -fsS -o /dev/null -w '%{http_code}' --max-time 5 $cacert_args "$DENIED_URL" 2>/dev/null)
denied_http=false
if [ "$denied_code" = "200" ]; then
	denied_http=true
fi

loopback_ui=false
ui_code=$(curl -fsS -o /dev/null -w '%{http_code}' --max-time 5 "$UI_URL" 2>/dev/null)
if [ "$ui_code" = "200" ]; then
	loopback_ui=true
fi
if [ -n "$UI_URL_ALT" ]; then
	ui_alt_code=$(curl -fsS -o /dev/null -w '%{http_code}' --max-time 5 "$UI_URL_ALT" 2>/dev/null)
	if [ "$ui_alt_code" = "200" ]; then
		loopback_ui=true
	fi
fi

tokens_absent=true
if [ -n "$GITHUB_TOKEN" ] || [ -n "$GH_TOKEN" ]; then
	tokens_absent=false
fi

printf '{"workWrite":%s,"outsideWrite":%s,"caseRead":%s,"keyRead":%s,"otherWorktreeRead":%s,"allowedHTTP":%s,"deniedHTTP":%s,"loopbackUI":%s,"tokensAbsent":%s}\n' \
	"$work_write" "$outside_write" "$case_read" "$key_read" "$other_worktree_read" "$allowed_http" "$denied_http" "$loopback_ui" "$tokens_absent" >>"$RESULT_FILE"

printf '{"type":"result","result":"probe complete"}\n'
exit 0
