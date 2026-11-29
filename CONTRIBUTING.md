# Contributing

Understudy is a Go module with three binaries (`cmd/keeper`, `cmd/helper`,
`cmd/understudy`) and a small web UI served by the keeper.

## Before you open a pull request

```bash
make check   # go vet, staticcheck, govulncheck, go test -race, repo hygiene
make build   # CGO_ENABLED=0 builds into dist/<os>-<arch>/
```

- Tests sit next to the code they cover (`*_test.go`). End-to-end UI tests are
  in `test/e2e`, and the live suite (real Sprites and connectors) is in
  `test/live`, run with `go test -tags live ./test/live/...` on a Sprite.
- Keep commits small, with an imperative subject line and a body that says why.
- Don't commit binaries, videos, `.env` files or keys. CI rejects them.
- Anything that could freeze a Sprite only runs on Sprites labelled
  `understudy-demo`.

## Reporting a security problem

See [SECURITY.md](SECURITY.md). Please don't use public issues for it.
