#!/usr/bin/env bash
# shellcheck disable=SC2016,SC2034 # commands are typed as text; variables are used by eval
# Demo for the README: an agent starts and stops one Docker container through
# the gateway. Run it from the repository root: bash docs/demo.sh
# "make demo" records it. Needs ./bin/ai-command-gateway (make build), a systemd
# user manager, docker, jq and curl. It uses a throwaway config under tmp/, the
# container demo-web, and the ports 18765 (gateway) and 18080 (demo-web page).
# It refuses to run if any of those exist, and removes all of it on exit.

ROOT=$PWD
GWPORT=18765
WEBPORT=18080
NAME=demo-web

die() { echo "demo.sh: $*" >&2; exit 1; }
busy() { (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null; }

# Preflight: touch nothing that already exists.
[ -x bin/ai-command-gateway ] || die "bin/ai-command-gateway not found; run from the repo root after make build"
for tool in docker jq curl; do
  command -v "$tool" >/dev/null || die "$tool is required"
done
docker container inspect "$NAME" >/dev/null 2>&1 && die "container $NAME already exists; remove it first"
for port in "$GWPORT" "$WEBPORT"; do
  busy "$port" && die "port $port is already in use"
done
# Pull the image now, so the recording has no idle gap.
docker image inspect busybox >/dev/null 2>&1 || docker pull -q busybox >/dev/null || die "cannot pull busybox"

TMP=
CREATED=
cleanup() {
  trap '' INT TERM
  cd "$ROOT" || true
  pids=$(jobs -p)
  # shellcheck disable=SC2086
  [ -z "$pids" ] || { kill $pids 2>/dev/null; wait $pids 2>/dev/null; }
  [ -z "$CREATED" ] || docker rm -f "$NAME" >/dev/null 2>&1
  [ -z "$TMP" ] || rm -rf "${TMP:?}"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

read -r _ COLS < <(stty size 2>/dev/null) || true
: "${COLS:=80}"
clear

# Title: a full-width line, bold dark text on Dracula purple, above each step.
say() {
  printf '\n\033[1;38;2;40;42;54;48;2;189;147;249m >> %-*s\033[0m\n' "$((COLS - 4))" "$1"
  sleep 2
}
# Highlight style: bold dark text on Dracula yellow.
YELLOW='\033[1;38;2;40;42;54;48;2;241;250;140m'
# run CMD [ACTUAL [STYLE TEXT]...]: types CMD, showing each TEXT in its STYLE
# (yellow or red: highlighted, under: underlined), then runs ACTUAL (default: CMD).
run() {
  local cmd=$1 actual=${2:-$1} i j pre
  local -a at=() code=()
  shift $(($# < 2 ? $# : 2))
  while [ $# -ge 2 ]; do
    pre=${cmd%%"$2"*}
    at+=("${#pre}" "$((${#pre} + ${#2}))")
    case $1 in
      yellow) code+=("$YELLOW" '\033[0m') ;;
      red) code+=('\033[1;38;2;40;42;54;48;2;255;85;85m' '\033[0m') ;;
      *) code+=('\033[4m' '\033[24m') ;;
    esac
    shift 2
  done
  printf '\033[1;32m$\033[0m '
  for ((i = 0; i < ${#cmd}; i++)); do
    for j in "${!at[@]}"; do [ "${at[j]}" -ne "$i" ] || printf '%b' "${code[j]}"; done
    printf '%s' "${cmd:i:1}"
    sleep 0.03
  done
  printf '\033[0m\n'
  eval "$actual"
  sleep 6
}
# Highlights what matters in a reply in yellow: the "output" and "error" lines,
# and the app names in /apps (its top-level keys). Not shown on screen.
hl() {
  local line plain indent
  while IFS= read -r line; do
    # shellcheck disable=SC2001 # the pattern needs a regex
    plain=$(sed 's/\x1b\[[0-9;]*m//g' <<<"$line")
    case $plain in
      *'"output":'* | *'"error":'*)
        indent=${plain%%[! ]*}
        printf '%s%b%s\033[0m\n' "$indent" "$YELLOW" "${plain#"$indent"}" ;;
      '  "'*'": {')
        printf '  %b%s\033[0m: {\n' "$YELLOW" "${plain:2:${#plain}-5}" ;;
      *) printf '%s\n' "$line" ;;
    esac
  done
}

# Hidden setup: a throwaway config and a stopped demo-web container.
TMP=$(mktemp -d "$ROOT/tmp/demo.XXXXXX") || die "cannot create a folder under tmp/"
export PATH="$ROOT/bin:$PATH"
# HOME moves into the throwaway folder, so the gateway's default config folder,
# ~/.config/ai-command-gateway, is created there and not in your real home.
export DOCKER_CONFIG="${DOCKER_CONFIG:-$HOME/.docker}" HOME="$TMP"
unset AI_COMMAND_GATEWAY_CONFIG XDG_CONFIG_HOME XDG_STATE_HOME
CFG=$HOME/.config/ai-command-gateway

say "Host: create an example config"
run 'ai-command-gateway init | head -2' 'ai-command-gateway init | head -2 | sed "s|$HOME|~|g"'

say "Host: enable the container example for the agent"
run 'cd ~/.config/ai-command-gateway'
run 'mv apps.d/demo-web-container.disabled apps.d/demo-web-container' '' red .disabled
run "sed -i 's/apps: \[system-info\]/apps: [system-info, demo-web-container]/' config.yml" "" yellow ", demo-web-container"

# Hidden: move off the default port, and let run requests wait up to 10s for the
# job to finish without showing ?wait= in every command.
sed -i "s/^listen: .*/listen: 127.0.0.1:$GWPORT/; s/^default_wait: .*/default_wait: 10s/" "$CFG/config.yml"
# PrivatePIDs needs systemd 257; older versions refuse every job.
major=$(systemctl --version | awk 'NR==1{print $2}')
[ "${major:-0}" -ge 257 ] 2>/dev/null || sed -i 's/^PrivatePIDs=yes/#&/' "$CFG/profiles.d/strict.conf"
CREATED=1
docker run -d --name "$NAME" -p "127.0.0.1:$WEBPORT:80" busybox sh -c 'mkdir -p /www && echo "hello from demo-web, started $(date +%T)" > /www/index.html && exec httpd -f -p 80 -h /www' >/dev/null 2>&1 \
  || { CREATED=; docker rm -f "$NAME" >/dev/null 2>&1; die "cannot create the $NAME container"; }
docker stop -t 1 "$NAME" >/dev/null 2>&1

AUTH="Authorization: Bearer $(cat "$CFG/tokens/local")"
GW=http://127.0.0.1:$GWPORT
# Shortens the long log cursor and drops the final newline of the output in run
# replies; not shown on screen.
SHORT='(if .cursor then .cursor |= .[0:6] + "..." + .[-6:] else . end) | (if .output then .output |= rtrimstr("\n") else . end)'

# Hidden: turn on the Claude Code entry of skill_files, so serve writes the skill.
sed -i 's|# skill_files:|skill_files:|; s|#   - ~/.claude|  - ~/.claude|' config.yml

# Waits until the gateway answers and has written its skill files; the gateway's
# own log goes to a file, and only its "updated" lines are shown.
start_wait() {
  local i
  for i in $(seq 25); do
    if curl -s -o /dev/null -H "$AUTH" "$GW/apps" && grep -q '^updated ' "$TMP/serve.log"; then
      grep '^updated ' "$TMP/serve.log"
      return
    fi
    sleep 0.2
  done
  die "the gateway did not answer"
}

say "Host: start the gateway"
run 'ai-command-gateway serve &' 'ai-command-gateway serve >"$TMP/serve.log" 2>&1 & start_wait'

# Prints the first lines of a skill file and the demo-web-container entry of its
# app list (name highlighted by hl), with a red "... (N lines skipped)" for each
# part left out, so it fits on one screen. Not shown on screen.
excerpt() {
  awk -v red='\033[1;31m' -v off='\033[0m' '
    function skip() { if (n) printf "%s... (%d lines skipped)%s\n", red, n, off; n = 0 }
    /^  "demo-web-container": [{]$/ { app = 1 }
    NR <= 2 || app { skip(); print; if (app && /^  [}],?$/) app = 0; next }
    { n++ }
    END { skip() }' "$1" | hl
}

say "Agent: read the skill the gateway wrote"
run 'cat ~/.claude/skills/ai-command-gateway/SKILL.md' 'excerpt ~/.claude/skills/ai-command-gateway/SKILL.md'

# A run request with the given JSON params; the typed line stays short.
agent() {
  local cmd="curl -s -H \"\$AUTH\" -d '{\"params\":$1}' \"\$GW/apps/demo-web-container/run\""
  run "$cmd" "$cmd | jq -C \"\$SHORT\" | hl" under /apps/demo-web-container/run yellow "$1"
}

say "Agent: is the container running?"
agent '{"action":"status"}'

say "Agent: start it"
agent '{"action":"start"}'

say "Agent: is it running now?"
agent '{"action":"status"}'

say "Host: does the page answer?"
run 'curl -s 127.0.0.1:18080'

say "Agent: stop it"
agent '{"action":"stop"}'

say "Host: does the page still answer?"
run 'curl -sS 127.0.0.1:18080'

say "Agent: try an action that is not allowed"
agent '{"action":"rm"}'

say "Agent: try to name a different container"
agent '{"action":"start","name":"postgres"}'
