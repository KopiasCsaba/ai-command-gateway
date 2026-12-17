SHELL := /bin/bash
.DEFAULT_GOAL := help

BIN := bin/ai-command-gateway
VERSION ?= $(patsubst v%,%,$(shell git describe --tags --always --dirty 2>/dev/null || echo 0.8.0))
PKG := ./cmd/ai-command-gateway

# Demo recording tools, all kept under tmp/ (gitignored)
TOOLS := $(CURDIR)/tmp/tools
ASCIINEMA_VERSION := v3.2.1
AGG_VERSION := v1.9.0
UNAME_M := $(shell uname -m)

.PHONY: help build dist demo demo-tools test test-live race fuzz lint clean

help: ## Show this help
	@echo "Targets:"
	@sed -n -E 's/^([A-Za-z0-9_-]+):.*## (.*)$$/\1\t\2/p' $(MAKEFILE_LIST) | awk -F'\t' '{printf "  %-12s %s\n", $$1, $$2}'

build: ## Build a static executable at bin/ai-command-gateway (VERSION=... to override)
	CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags "-X main.version=$(VERSION)" -o $(BIN) $(PKG)

dist: ## Build static linux amd64+arm64 binaries and SHA256SUMS in dist/ (VERSION=... to override)
	rm -rf dist && mkdir -p dist
	for arch in amd64 arm64; do \
		CGO_ENABLED=0 GOOS=linux GOARCH=$$arch go build -trimpath -buildvcs=false -ldflags "-X main.version=$(VERSION)" -o dist/ai-command-gateway-linux-$$arch $(PKG) || exit 1; \
	done
	cd dist && sha256sum ai-command-gateway-linux-* > SHA256SUMS

demo-tools: ## Install asciinema and agg into tmp/tools/bin (skipped when already there)
	@mkdir -p $(TOOLS)/bin
	@test -x $(TOOLS)/bin/asciinema || { curl -fsSL -o $(TOOLS)/bin/asciinema \
		https://github.com/asciinema/asciinema/releases/download/$(ASCIINEMA_VERSION)/asciinema-$(UNAME_M)-unknown-linux-musl \
		&& chmod +x $(TOOLS)/bin/asciinema; }
	@test -x $(TOOLS)/bin/agg || { curl -fsSL -o $(TOOLS)/bin/agg \
		https://github.com/asciinema/agg/releases/download/$(AGG_VERSION)/agg-$(UNAME_M)-unknown-linux-musl \
		&& chmod +x $(TOOLS)/bin/agg; }

demo: build demo-tools ## Record docs/assets/demo.gif by running docs/demo.sh (needs a systemd user manager, docker and jq)
	@mkdir -p tmp
	$(TOOLS)/bin/asciinema rec -q --headless --overwrite --window-size 92x24 -c "bash docs/demo.sh" tmp/demo.cast
	$(TOOLS)/bin/agg --theme dracula --font-size 14 --fps-cap 15 --idle-time-limit 8 --last-frame-duration 6 tmp/demo.cast docs/assets/demo.gif

test: ## Run the unit and HTTP tests (no systemd needed)
	go test ./...

test-live: build ## Run tests that need a live systemd user manager (tag "live")
	GATEWAY_BINARY="$(CURDIR)/$(BIN)" go test -tags live -count=1 ./...

race: ## Run the tests with the race detector (needs cgo and a C compiler)
	go test -race -count=1 ./...

fuzz: ## Fuzz request parsing for 10 seconds
	go test -run='^$$' -fuzz=FuzzBuildInvocation -fuzztime=10s ./internal/gw

lint: ## Check formatting and run go vet (also with the live tag)
	@test -z "$$(gofmt -l cmd internal)" || { gofmt -l cmd internal; exit 1; }
	go vet ./...
	go vet -tags live ./...

clean: ## Remove build output (bin/, dist/)
	rm -rf bin dist

