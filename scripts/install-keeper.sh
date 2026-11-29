#!/usr/bin/env bash
# Installs the Understudy keeper on the Sprite it runs on (PRD 22.3).
#
#   sprite exec -s understudy-keeper -- bash -c \
#     "curl -fsSL https://raw.githubusercontent.com/<owner>/understudy/main/scripts/install-keeper.sh | bash"
#
# It builds from source because the project publishes no binaries: there are
# no GitHub releases, and Actions artifacts need a token even on public repos.
# With UNDERSTUDY_PREBUILT=1 it skips the build and uses binaries already
# copied to ~/.understudy/bin with `sprite exec --file`.
set -euo pipefail

REPO="${UNDERSTUDY_REPO:-winsznx/understudy}"
COMMIT="${UNDERSTUDY_COMMIT:-main}"
DATA_DIR="${UNDERSTUDY_DATA_DIR:-/home/sprite/.understudy}"
BIN_DIR="$DATA_DIR/bin"
GO_DIR="$DATA_DIR/go"
SRC_DIR="$DATA_DIR/src"

say() { printf '%s\n' "$*"; }
die() { printf 'install-keeper: %s\n' "$*" >&2; exit 1; }

case "$(uname -m)" in
  x86_64|amd64) ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  *) die "unsupported architecture $(uname -m)" ;;
esac

mkdir -p "$BIN_DIR"
chmod 700 "$DATA_DIR"

if [ "${UNDERSTUDY_PREBUILT:-0}" != "1" ]; then
  command -v git >/dev/null || die "git is missing"

  say "Fetching the source ($REPO at $COMMIT)…"
  if [ -d "$SRC_DIR/.git" ]; then
    git -C "$SRC_DIR" fetch --quiet origin
  else
    git clone --quiet "https://github.com/$REPO" "$SRC_DIR"
  fi
  git -C "$SRC_DIR" -c advice.detachedHead=false checkout --quiet "$COMMIT"

  want=$(awk '/^toolchain go/ {sub("toolchain ", ""); print; exit}' "$SRC_DIR/go.mod")
  [ -n "$want" ] || want="go$(awk '/^go [0-9]/ {print $2; exit}' "$SRC_DIR/go.mod")"
  have=""
  if command -v go >/dev/null; then have=$(go env GOVERSION); fi
  GO=go
  if [ "$have" != "$want" ] && [ "$(printf '%s\n%s\n' "$want" "$have" | sort -V | tail -1)" != "$have" ]; then
    say "Installing $want (found ${have:-none})…"
    tarball="$want.linux-$ARCH.tar.gz"
    sum=$(curl -fsSL 'https://go.dev/dl/?mode=json&include=all' \
      | tr ',' '\n' | grep -A3 "\"filename\": *\"$tarball\"" | grep '"sha256"' | head -1 \
      | sed -E 's/.*"sha256": *"([0-9a-f]{64})".*/\1/')
    [ ${#sum} -eq 64 ] || die "couldn't find the checksum for $tarball on go.dev"
    tmp=$(mktemp -d)
    trap 'rm -rf "$tmp"' EXIT
    curl -fsSL -o "$tmp/$tarball" "https://go.dev/dl/$tarball"
    echo "$sum  $tmp/$tarball" | sha256sum -c --quiet - || die "checksum mismatch for $tarball"
    rm -rf "$GO_DIR"
    mkdir -p "$GO_DIR"
    tar -C "$GO_DIR" --strip-components=1 -xzf "$tmp/$tarball"
    GO="$GO_DIR/bin/go"
  fi

  say "Building keeper, helper and CLI…"
  (cd "$SRC_DIR" && GOTOOLCHAIN=local PATH="$(dirname "$(command -v "$GO")"):$PATH" \
    make build OUT="$BIN_DIR" GOOS=linux GOARCH="$ARCH" VERSION="$(git -C "$SRC_DIR" rev-parse --short HEAD)")
fi

for b in keeper understudy-helper understudy; do
  [ -x "$BIN_DIR/$b" ] || die "missing $BIN_DIR/$b"
done
sudo -n ln -sf "$BIN_DIR/understudy" /usr/local/bin/understudy 2>/dev/null \
  || ln -sf "$BIN_DIR/understudy" "$HOME/.local/bin/understudy" 2>/dev/null || true

say "Creating the keeper service…"
if sprite-env services get keeper >/dev/null 2>&1; then
  sprite-env services restart keeper --duration 2s >/dev/null || true
else
  sprite-env services create keeper \
    --cmd "$BIN_DIR/keeper" \
    --dir "$DATA_DIR" \
    --env "UNDERSTUDY_DATA_DIR=$DATA_DIR" \
    --http-port 8080 \
    --no-stream
fi

say "Making the keeper's URL public (it has its own sign-in)…"
if ! "$BIN_DIR/understudy" url-public; then
  say "Couldn't set it from here. Run this on your laptop, then continue:"
  say "  sprite url update --auth public -s ${UNDERSTUDY_KEEPER_NAME:-understudy-keeper}"
fi

"$BIN_DIR/understudy" login
