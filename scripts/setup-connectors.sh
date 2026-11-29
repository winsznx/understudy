#!/usr/bin/env bash
# Creates Understudy's connectors through the Sprites API, with the access
# policies they need (docs/connectors.md). Run it on your laptop after
# `sprite login`, from the repo root:
#
#   scripts/setup-connectors.sh            create or update the key connectors, print the Box sign-in link
#   scripts/setup-connectors.sh --policies set access policies on connectors made in the dashboard (Box)
#
# It reads keys from .env and sends them on stdin, so they never appear on
# screen, in shell history or in the process list. It prints only connector
# names, IDs and HTTP statuses. Empty keys are skipped.
set -euo pipefail

cd "$(dirname "$0")/.."
command -v sprite >/dev/null || { echo "sprite CLI not found; install it and run sprite login" >&2; exit 1; }
command -v jq >/dev/null || { echo "jq not found" >&2; exit 1; }
[ -f .env ] || { echo ".env not found" >&2; exit 1; }

value() {
  # Last assignment wins, as in a shell. Quotes around the value are removed.
  sed -n "s/^$1=//p" .env | tail -1 | tr -d '[:space:]' | sed -e 's/^"\(.*\)"$/\1/' -e "s/^'\(.*\)'$/\1/"
}

api() {
  # api METHOD PATH  (body on stdin, response on stdout)
  sprite api "$2" -- -s -X "$1" -H 'Content-Type: application/json' --data-binary @- 2>/dev/null
}

say() { printf '%s\n' "$*"; }

policy_keeper='{"sprite_labels":["understudy-keeper"]}'
policy_shared='{"sprite_labels":["understudy-box"]}'

report() {
  # report NAME RESPONSE
  local id err
  id=$(printf '%s' "$2" | jq -r '(.connection.id // .id // .connection_id // empty)' 2>/dev/null || true)
  err=$(printf '%s' "$2" | jq -r '(.error.message // .error // .message // empty)' 2>/dev/null || true)
  if [ -n "$id" ]; then
    say "✓ $1 connector ready ($id)"
  else
    say "✗ $1 connector: ${err:-unexpected reply}"
  fi
}

api_key_connector() {
  # api_key_connector PROVIDER LABEL ENVVAR POLICY
  local key
  key=$(value "$3")
  if [ -z "$key" ]; then
    say "- $2 skipped: $3 is empty in .env"
    return
  fi
  report "$2" "$(jq -n --arg p "$1" --arg k "$key" --argjson pol "$4" '{provider:$p, api_key:$k, access_policy:$pol}' | api POST /v1/oauth/connections/api_key)"
}

set_policies() {
  local list
  list=$(sprite api /v1/oauth/connections -- -s 2>/dev/null)
  printf '%s' "$list" | jq -r '.connections[] | "\(.id) \(.provider)"' | while read -r id provider; do
    case "$provider" in
      box|pushover) pol=$policy_shared ;;
      custom_api|typesafe|ollama|discourse) pol=$policy_keeper ;;
      *) continue ;;
    esac
    reply=$(jq -n --argjson pol "$pol" '{access_policy:$pol}' | api PUT "/v1/oauth/connections/$id")
    report "$provider policy" "$reply"
  done
}

if [ "${1:-}" = "--policies" ]; then
  set_policies
  exit 0
fi

token=$(value UNDERSTUDY_SPRITES_TOKEN)
if [ -z "$token" ]; then
  say "- Sprites API skipped: UNDERSTUDY_SPRITES_TOKEN is empty in .env"
else
  report "Sprites API" "$(jq -n --arg t "$token" --argjson pol "$policy_keeper" '{
      name: "sprites-api",
      base_api_url: "https://api.sprites.dev",
      access_token: $t,
      auth_method: "header",
      auth_header_prefix: "Bearer",
      test_url: "https://api.sprites.dev/v1/sprites",
      description: "Understudy keeper: watch Sprites, build standbys, step in",
      access_policy: $pol
    }' | api POST /v1/oauth/connections/custom_api)"
fi

api_key_connector typesafe "TypeSafe (Jev)" UNDERSTUDY_SETUP_TYPESAFE_KEY "$policy_keeper"
api_key_connector ollama "Ollama Cloud" UNDERSTUDY_SETUP_OLLAMA_KEY "$policy_keeper"
api_key_connector pushover "Pushover" UNDERSTUDY_SETUP_PUSHOVER_APP_TOKEN "$policy_shared"

box=$(sprite api "/v1/oauth/box/authorize" -- -s 2>/dev/null | jq -r '.authorize_url // empty' || true)
if [ -n "$box" ]; then
  say ""
  say "Box needs your OK in a browser. Open this link, approve, then run:"
  say "  scripts/setup-connectors.sh --policies"
  say "$box"
else
  say "- Box: couldn't get a sign-in link; add Box in the dashboard under Connectors, then run --policies"
fi
