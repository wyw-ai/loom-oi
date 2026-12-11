#!/bin/sh
set -eu
oic_ctl() { /usr/local/bin/oic --config /etc/loom-oic.yaml "$@"; }
/usr/local/bin/oic --config /etc/loom-oic.yaml start --foreground &
pid=$!
stop() {
    kill -TERM "$pid" 2>/dev/null || true
    wait "$pid" || true
}
trap 'stop' EXIT
trap 'exit 0' TERM INT
tries=0
until oic_ctl status >/dev/null 2>&1; do
    kill -0 "$pid"
    tries=$((tries + 1))
    [ "$tries" -lt 60 ] || exit 1
    sleep 1
done
for app in filesystem shell; do
    oic_ctl load "/opt/oi/apps/$app/app.yaml" >/dev/null
done
# A failed optional App does not withdraw a ready file and terminal pair.
oic_ctl load /opt/oi/apps/skills/app.yaml >/dev/null || echo "Skills not ready" >&2
wait "$pid"
trap - EXIT
