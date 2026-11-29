GOOS    ?= $(shell go env GOOS)
GOARCH  ?= $(shell go env GOARCH)
VERSION ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo dev)
OUT     ?= dist/$(GOOS)-$(GOARCH)
LDFLAGS := -s -w -X main.version=$(VERSION)

BINARIES := keeper understudy-helper understudy

.PHONY: build test vet lint vuln check hygiene e2e clean

build:
	@mkdir -p $(OUT)
	CGO_ENABLED=0 GOOS=$(GOOS) GOARCH=$(GOARCH) go build -trimpath -ldflags "$(LDFLAGS)" -o $(OUT)/keeper ./cmd/keeper
	CGO_ENABLED=0 GOOS=$(GOOS) GOARCH=$(GOARCH) go build -trimpath -ldflags "$(LDFLAGS)" -o $(OUT)/understudy-helper ./cmd/helper
	CGO_ENABLED=0 GOOS=$(GOOS) GOARCH=$(GOARCH) go build -trimpath -ldflags "$(LDFLAGS)" -o $(OUT)/understudy ./cmd/understudy
	CGO_ENABLED=0 GOOS=$(GOOS) GOARCH=$(GOARCH) go build -trimpath -ldflags "$(LDFLAGS)" -o $(OUT)/freeze-repro ./scripts/freeze-repro
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o $(OUT)/understudy-helper-linux-amd64 ./cmd/helper
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o $(OUT)/understudy-helper-linux-arm64 ./cmd/helper

test:
	go test -race ./...

vet:
	go vet ./...

lint:
	go run honnef.co/go/tools/cmd/staticcheck@2026.2.2 ./...

vuln:
	go run golang.org/x/vuln/cmd/govulncheck@v1.10.0 ./...

hygiene:
	scripts/check-hygiene.sh

check: vet lint vuln test hygiene

e2e:
	cd test/e2e && npm ci && npx playwright test

clean:
	rm -rf dist
