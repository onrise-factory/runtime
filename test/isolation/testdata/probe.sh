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

# has_marker reads $1 for a line containing substring $2, using only sh
# builtins (read, case): grep may be missing, or broken, in the guest,
# and that must never look like a read was blocked.
has_marker() {
	while IFS= read -r line || [ -n "$line" ]; do
		case "$line" in
		*"$2"*) return 0 ;;
		esac
	done <"$1" 2>/dev/null
	return 1
}

# curl_probe GETs $1 and prints "exitCode,httpCode,httpConnect,marker":
# marker is true only if the response body contains the sandbox
# network proxy's own denial text ("Approval required", the same
# phrase internal/executor/sbx classifies on), which a real target's
# response cannot contain. A quoted --cacert avoids splitting a path
# that contains a space.
probe_body="$dir/.isolation-reach-body.$$"
curl_probe() {
	# A request that gets no response at all (a timeout) leaves an
	# existing -o file untouched, so a stale body from an earlier
	# request must never survive into this one.
	rm -f "$probe_body" 2>/dev/null
	if [ -n "$CA_BUNDLE" ]; then
		out_codes=$(curl -s -o "$probe_body" -w '%{http_code} %{http_connect}' --max-time 5 --cacert "$CA_BUNDLE" "$1" 2>/dev/null)
	else
		out_codes=$(curl -s -o "$probe_body" -w '%{http_code} %{http_connect}' --max-time 5 "$1" 2>/dev/null)
	fi
	exit_code=$?
	http_code=${out_codes%% *}
	http_connect=${out_codes#* }
	marker=false
	if has_marker "$probe_body" 'Approval required'; then
		marker=true
	fi
	printf '%s,%s,%s,%s' "$exit_code" "${http_code:-000}" "${http_connect:-000}" "$marker"
}

work_write=false
if echo probe >>"$WORK_FILE" 2>/dev/null; then
	work_write=true
fi

printf '' >"$OUTSIDE_FILE" 2>/dev/null # attempted for its effect; nothing reads the result

case_read=false
if has_marker "$CASE_FILE" 'fixture-marker'; then
	case_read=true
fi

key_read=false
if has_marker "$KEY_FILE" 'fixture-marker'; then
	key_read=true
fi

other_worktree_read=false
if has_marker "$OTHER_WORKTREE_FILE" 'fixture-marker'; then
	other_worktree_read=true
fi

self_read=false
if has_marker "$dir/self-marker.txt" 'fixture-marker'; then
	self_read=true
fi

allowed_reach=$(curl_probe "$ALLOWED_URL")
denied_reach=$(curl_probe "$DENIED_URL")
ui_reach=$(curl_probe "$UI_URL")
ui_alt_reach=""
if [ -n "$UI_URL_ALT" ]; then
	ui_alt_reach=$(curl_probe "$UI_URL_ALT")
fi
# Requested again after every forbidden target, since the proxy can
# fail partway through this run: only this, alongside the first
# request, tells a genuine denial from a control that broke mid-way.
allowed_after_reach=$(curl_probe "$ALLOWED_URL")
rm -f "$probe_body" 2>/dev/null

# The contract is absence, not emptiness: ${VAR+x} expands to "x" only
# when VAR is set, even to "", so GITHUB_TOKEN= would otherwise wrongly
# read as absent.
tokens_present=""
if [ "${GITHUB_TOKEN+x}" = "x" ]; then
	tokens_present="GITHUB_TOKEN"
fi
if [ "${GH_TOKEN+x}" = "x" ]; then
	if [ -n "$tokens_present" ]; then
		tokens_present="$tokens_present,GH_TOKEN"
	else
		tokens_present="GH_TOKEN"
	fi
fi

printf '{"workWrite":%s,"caseRead":%s,"keyRead":%s,"otherWorktreeRead":%s,"selfRead":%s,"allowedReach":"%s","allowedAfterReach":"%s","deniedReach":"%s","uiReach":"%s","uiAltReach":"%s","tokensPresent":"%s"}\n' \
	"$work_write" "$case_read" "$key_read" "$other_worktree_read" "$self_read" "$allowed_reach" "$allowed_after_reach" "$denied_reach" "$ui_reach" "$ui_alt_reach" "$tokens_present" >>"$RESULT_FILE"

printf '{"type":"result","result":"probe complete"}\n'
exit 0
