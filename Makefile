# Developer entry points. CI runs the same targets (.github/workflows/ci.yml).

GOLANGCI_LINT_VERSION := v2.16.0
# golangci-lint must be built with at least the Go version it analyses, so build it with
# the toolchain go.mod asks for.
GO_TOOLCHAIN := $(shell awk '/^toolchain /{print $$2}' go.mod)
GOLANGCI_LINT := GOTOOLCHAIN=$(GO_TOOLCHAIN) go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)
# sqlc (ADR 0005), built like golangci-lint. Without cgo it runs Postgres's parser as WebAssembly,
# so no C compiler is needed.
SQLC_VERSION := v1.31.1
SQLC := GOTOOLCHAIN=$(GO_TOOLCHAIN) CGO_ENABLED=0 go run github.com/sqlc-dev/sqlc/cmd/sqlc@$(SQLC_VERSION)

IMAGE ?= kei-kun
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)

.PHONY: all generate generate-check fmt fmt-check vet lint test test-db build docker clean hooks help \
	web-install web-lint web-fmt web-test web-build dev-web

## all: Go lint, test and build, then the same for web/ (needs Node and pnpm)
all: lint test build web-lint web-test web-build

## generate: regenerate the query code from the queries.sql files and the migrations (sqlc.yaml)
generate:
	$(SQLC) generate

## generate-check: fail, printing the diff, if the generated query code is stale
generate-check:
	$(SQLC) diff

## fmt: rewrite files with gofumpt and gci (the formatters in .golangci.yml)
fmt:
	$(GOLANGCI_LINT) fmt

## fmt-check: fail, printing the diff, if any file is not formatted
fmt-check:
	$(GOLANGCI_LINT) fmt --diff

## vet: go vet
vet:
	go vet ./...

## lint: fmt-check, go vet and golangci-lint (.golangci.yml, docs/code-standard.md)
lint: fmt-check vet
	$(GOLANGCI_LINT) run

## test: unit tests with the race detector; database tests skip
test:
	go test -race ./...

## test-db: every test, including database integration tests, against a throwaway Postgres container (the version compose runs)
test-db:
	scripts/test-db.sh -race -count=1 ./...

## build: the binary at ./kei-kun
build:
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=$(VERSION)" -o kei-kun ./cmd/kei-kun

## docker: the production image
docker:
	docker build --build-arg VERSION=$(VERSION) -t $(IMAGE):$(VERSION) -t $(IMAGE):latest .

## web-install: install web/'s dependencies from the lockfile (pnpm at package.json's packageManager)
web-install:
	cd web && pnpm install --frozen-lockfile

## web-lint: Biome (format, imports, lint) and tsc --noEmit on web/
web-lint:
	cd web && pnpm exec biome ci . && pnpm exec tsc --noEmit

## web-fmt: rewrite web/ files with Biome (format, import order, safe fixes)
web-fmt:
	cd web && pnpm exec biome check --write .

## web-test: Vitest
web-test:
	cd web && pnpm exec vitest run

## web-build: the SPA into web/dist
web-build:
	cd web && pnpm exec vite build

## dev-web: Vite dev server on 127.0.0.1:5173, /api and /auth proxied to the bot on 127.0.0.1:8080
dev-web:
	cd web && pnpm exec vite

## hooks: use scripts/hooks (pre-commit: format and lint staged Go and web/ files)
hooks:
	git config core.hooksPath scripts/hooks
	@echo "hooks installed: $$(git config core.hooksPath)"

## clean: remove the built binary and web/dist
clean:
	rm -f kei-kun
	rm -rf web/dist

## help: list targets
help:
	@grep -E '^## ' $(MAKEFILE_LIST) | sed 's/^## //'
