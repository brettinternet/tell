#!/bin/sh
# Usage: tell listen.routes[].run action receiving a Pushover acknowledgement
# envelope on stdin. Cancels the tier-1 Pushover tag and any pending Noon
# escalation tier jobs matching data.key (the inc-<hash> prefix used by
# raise.sh, so no raw incident text enters the callback URL).
set -u

: "${CRITICAL=$HOME/.config/tell/critical.yaml}"

key=$(jq -r '.data.key // empty') || exit 1
case "$key" in
    ''|*[!A-Za-z0-9._:-]*)
        echo 'ack-callback: missing or invalid data.key' >&2
        exit 1
        ;;
esac

tell --config "$CRITICAL" pushover cancel --tag "$key" </dev/null
cancelled=$?

jobs=$(noon --user --json list </dev/null | jq -r --arg p "$key-t" \
    '.jobs[] | select(.name | startswith($p)) | select(.ended | not) | .name') || exit 1

if [ -z "$jobs" ]; then
    exit "$cancelled"
fi

# shellcheck disable=SC2086 # job names never contain spaces
noon --user cancel $jobs </dev/null || exit 1
exit "$cancelled"
