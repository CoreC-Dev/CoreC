# CoreC Makefile — one-command gate reproduction
#
# Usage:
#   make pre-commit  — run the fast gates (including tools parity)
#   make gates       — add short race tests, coverage and gate regressions
#   make test-gates  — exercise failure paths in temporary repositories
#   make build       — build the binary
#   make test        — run short tests with race detector
#   make lint        — run golangci-lint (auto-installs the pinned version)
#   make fix         — apply go fix modernizers to fixpoint
#   make fix-check   — fail when go fix still has fixes to apply
#   make arch        — run architecture structure tests
#   make taste       — run taste invariant tests
#   make docs        — run document lint
#   make cover       — generate coverage report
#   make install-hooks — install git pre-commit hook

.PHONY: all gates pre-commit test-gates build test test-all lint fix fix-check vet arch taste docs parity cover cover-gate install-hooks clean
.NOTPARALLEL: pre-commit gates

# The lint tool version is pinned here (single source of truth);
# `make lint` self-installs it.
GOLANGCI_VERSION ?= v2.15.0
GOLANGCI ?= $(or $(shell go env GOBIN),$(shell go env GOPATH)/bin)/golangci-lint
GOFLAGS  ?= -race

all: gates

build:
	go build -o corec ./cmd/corec

test:
	go test $(GOFLAGS) -short -timeout 120s ./...

test-all:
	go test $(GOFLAGS) -timeout 300s ./...

lint:
	@set -e; \
	bin="$(GOLANGCI)"; \
	if [ ! -x "$$bin" ]; then \
		echo ">> installing golangci-lint $(GOLANGCI_VERSION)"; \
		go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_VERSION); \
	fi; \
	version=$$("$$bin" version --short) || { \
		echo "Cannot verify $$bin version (expected $(GOLANGCI_VERSION))" >&2; exit 1; \
	}; \
	if [ "v$${version#v}" != "$(GOLANGCI_VERSION)" ]; then \
		echo "$$bin: expected $(GOLANGCI_VERSION), got '$$version'" >&2; \
		echo "Run: go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_VERSION)" >&2; exit 1; \
	fi; \
	echo "golangci-lint $(GOLANGCI_VERSION)"; \
	exec "$$bin" run --timeout 5m

vet:
	go vet ./...

# Code modernization — apply go fix to fixpoint (a single pass can enable
# further fixes, e.g. min/max nesting), then format.
fix:
	@for i in 1 2 3 4 5; do \
		go fix ./... || exit 1; \
		go fix -diff ./... >/dev/null 2>&1 && break; \
		[ $$i = 5 ] && { echo "❌ go fix did not reach a fixpoint in 5 rounds"; exit 1; }; \
	done
	gofmt -w .

# Modernization gate — the working tree must be a go fix fixpoint.
fix-check:
	go fix -diff ./...

# Architecture structure test — dependency direction enforcement
arch:
	go test -v ./archtest/

# Taste invariant tests — file size + structured logging
taste:
	go test -v ./tastetest/

# Document lint — dead links + required sections + orphan docs + package comments
docs:
	@bash scripts/check-docs.sh

# Coverage report
cover:
	go test -cover -coverprofile="$${COVERPROFILE:-cover.out}" ./...
	@bash -o pipefail -c 'go tool cover -func="$${COVERPROFILE:-cover.out}" | tail -1'

# Coverage gate — per-package + overall thresholds
cover-gate:
	@bash scripts/check-coverage.sh

# Tool-surface parity with the dashboard's AI assistant
# Skips (exit 0) when the sibling checkout is absent, so this repo builds alone.
parity:
	@node scripts/check-tools-parity.mjs --skip-if-missing

# Fast gates shared by the Git hook and the full local check.
pre-commit: vet lint fix-check arch taste docs parity
	@echo "✅ pre-commit gates passed"

test-gates:
	@bash scripts/test-gates.sh

gates: pre-commit test cover-gate test-gates
	@echo "✅ All gates passed"

install-hooks:
	@bash scripts/install-hooks.sh

.PHONY: integration agent-doctor agent-check agent-ux

integration:
	@bash scripts/check-integration.sh

agent-ux:
	@node scripts/agent.mjs ux

agent-doctor:
	@node scripts/agent.mjs doctor

agent-check:
	@node scripts/agent.mjs check

clean:
	rm -f corec cover.out
