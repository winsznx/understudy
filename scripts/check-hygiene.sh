#!/usr/bin/env bash
# Fails if the repository tracks binaries, videos, secrets or planning files
# (PRD RQ-3, RQ-12, RQ-13). Runs in CI and before every push.
set -euo pipefail

fail=0
report() { echo "hygiene: $1: $2"; fail=1; }

while IFS= read -r -d '' path; do
  case "$path" in
    *.mp4|*.mov|*.webm) report "video file" "$path" ;;
    *.pem|.env|*/.env) report "secret file" "$path" ;;
    PRD*.md|*/PRD*.md|RESEARCH_NOTES.md|*/RESEARCH_NOTES.md|SPONSOR_BEHAVIOUR.md|*/SPONSOR_BEHAVIOUR.md) report "planning file" "$path" ;;
    notes/*|*/notes/*|internal/*.md|internal/research/*) report "planning file" "$path" ;;
    *.local.*) report "local file" "$path" ;;
  esac
  if [ -f "$path" ]; then
    magic=$(head -c 4 "$path" | od -An -tx1 | tr -d ' \n')
    case "$magic" in
      7f454c46) report "ELF binary" "$path" ;;
      cffaedfe|cefaedfe|feedface|feedfacf|cafebabe) report "Mach-O binary" "$path" ;;
    esac
  fi
done < <(git ls-files -z)

if [ "$fail" -ne 0 ]; then
  exit 1
fi
echo "hygiene: clean"
