#!/usr/bin/env bash
# Copies locally built binaries (make build GOOS=linux GOARCH=amd64) onto the
# keeper Sprite and restarts the keeper. Used before the repo is public, when
# install-keeper.sh can't clone it. Each file is uploaded on its own with a
# few retries, because the file upload API sometimes answers 502, then all
# are renamed into place at once.
set -euo pipefail

KEEPER="${UNDERSTUDY_KEEPER_NAME:-understudy-keeper}"
SRC="${1:-dist/linux-amd64}"
D=/home/sprite/.understudy/bin
FILES="keeper understudy understudy-helper-linux-amd64 understudy-helper-linux-arm64 freeze-repro"

for f in $FILES; do
  [ -f "$SRC/$f" ] || { echo "missing $SRC/$f; run make build GOOS=linux GOARCH=amd64" >&2; exit 1; }
  for try in 1 2 3 4 5; do
    if sprite exec -s "$KEEPER" --no-stdin --file "$SRC/$f:$D/$f.new" -- chmod 755 "$D/$f.new" >/dev/null 2>&1; then
      echo "uploaded $f"
      break
    fi
    [ "$try" = 5 ] && { echo "couldn't upload $f" >&2; exit 1; }
    sleep 4
  done
done

sprite exec -s "$KEEPER" --no-stdin -- bash -c '
  set -e
  cd '"$D"'
  for f in '"$FILES"'; do mv -f "$f.new" "$f"; done
  cp -f understudy-helper-linux-amd64 understudy-helper.next
  mv -f understudy-helper.next understudy-helper
  sprite-env services restart keeper --duration 2s >/dev/null 2>&1 || true
'
sleep 2
url=$(sprite info -s "$KEEPER" 2>/dev/null | sed -n 's/^URL: //p')
curl -s "$url/healthz"
echo
