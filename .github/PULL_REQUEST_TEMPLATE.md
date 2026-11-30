## What changed

## Why

## How I tested it

- [ ] `make check` passes (vet, staticcheck, govulncheck, `go test -race`, hygiene)
- [ ] New or changed behaviour has a test next to the code
- [ ] Ran against a live Sprite (say which, demo or drill, and what happened), or not needed

## Safety

- [ ] Nothing new can delete a Sprite other than an `understudy-drill-*` rehearsal Sprite
- [ ] Nothing that could freeze a Sprite runs outside Sprites labelled `understudy-demo`
- [ ] No keys, tokens, file contents or secret matches in logs, fixtures or screenshots
