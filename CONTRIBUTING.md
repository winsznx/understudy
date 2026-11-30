# Contributing

Thanks for looking. Bug reports, fixes and small improvements are welcome. For a new
feature, open an issue first so we can agree on the shape before you write it.

## Layout

Understudy is one Go module with three binaries and a web UI the keeper serves:

| Path | What it is |
|---|---|
| `cmd/keeper` | The keeper service that runs on its own Sprite |
| `cmd/helper` | The helper service installed on each watched Sprite |
| `cmd/understudy` | The CLI on the keeper Sprite (`login`, `status`, `watch`, `step-in`, ...) |
| `internal/` | One package per job. [docs/architecture.md](docs/architecture.md) has the map. |
| `web/` | Templates and static files, embedded into the keeper |
| `scripts/` | Install, deploy, connector setup, repo hygiene and the freeze reproduction |
| `test/` | Contract tests, the Playwright UI suite and the live suite |

## Build and check

You need the Go toolchain named in `go.mod`.

```bash
make build   # CGO_ENABLED=0 builds into dist/<os>-<arch>/, plus linux helpers for amd64 and arm64
make check   # go vet, staticcheck, govulncheck, go test -race, scripts/check-hygiene.sh
```

CI runs the same checks on every push and pull request, builds for linux/amd64 and
linux/arm64, checks the helper stays under the filesystem API's 16 MiB write limit and
runs the UI suite.

## Tests

- Unit tests sit next to the code they cover (`*_test.go`).
- `test/contracts` checks the client code against recorded API responses.
- `test/e2e` is the Playwright suite for the keeper's screens: `make e2e`.
- `test/live` runs against real Sprites and connectors: `go test -tags live ./test/live/...`
  on a Sprite, with the `UNDERSTUDY_LIVE_*` variables from `.env.example` set.

## Trying a change on a real keeper

`make build GOOS=linux GOARCH=amd64`, then `scripts/deploy-keeper.sh` copies the
prebuilt binaries onto the keeper Sprite and restarts the keeper. It prints `/healthz`
when it's done.

## Rules

- Anything that could freeze or break a Sprite runs only on Sprites labelled
  `understudy-demo`. The code enforces this for `understudy simulate-freeze` and
  `scripts/freeze-repro`. Keep it that way.
- Never add a code path that deletes a Sprite other than an `understudy-drill-*`
  rehearsal Sprite.
- Never log file contents, secret matches, keys or tokens.
- Don't commit binaries, videos, `.env` files or keys. `scripts/check-hygiene.sh` fails
  the build if you do.
- Keep commits small, with an imperative subject line and a body that says why. If the
  change moves a number, put the measured number in the body.
- User-facing text lives in `internal/copy`. Write it in plain words: what happened, what
  Understudy is doing, and what the owner should do, if anything.

## Pull requests

Fill in the template. Say what changed, why, and how you tested it. If you ran anything
against a live Sprite, say which kind (demo or drill) and what happened.

## Security problems

Please don't open a public issue. See [SECURITY.md](SECURITY.md).

## Conduct

Everyone taking part follows the [Code of Conduct](CODE_OF_CONDUCT.md).
