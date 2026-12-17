#!/bin/sh
# Start, stop or check the demo-web container. The name is fixed here; the
# only input is the action, which the gateway has already checked.
set -eu
name=demo-web
case "${1:-}" in
  start) docker start "$name" >/dev/null && echo "$name started" ;;
  stop) docker stop -t 2 "$name" >/dev/null && echo "$name stopped" ;;
  status) docker inspect -f '{{.State.Status}}' "$name" 2>/dev/null | grep . || echo missing ;;
  *) echo "usage: run.sh start|stop|status" >&2; exit 2 ;;
esac
