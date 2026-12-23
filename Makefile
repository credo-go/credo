.PHONY: build test lint bench loadtest cover doc generate clean fmt vet check

# Force bash as shell (required on Windows for || true, rm -f, etc.)
SHELL := bash

# Variables
GO ?= go
GOLANGCI_LINT ?= golangci-lint
GOFLAGS ?=
COVERPROFILE ?= coverage.out
PKG := ./...

# The nested modules released in lockstep with the root module, one per line
# (CONTRIBUTING.md#adding-a-module).
NESTED_MODULES :=
NESTED_MODULES += observability
NESTED_MODULES += store/pglisten
NESTED_MODULES += store/sqldb

# in_nested runs its argument in every nested module, stopping at the first
# failure.
in_nested = set -e; for module in $(NESTED_MODULES); do echo "cd $$module && $(1)"; (cd "$$module" && $(1)); done

## build: Build the root module and every nested module
build:
	$(GO) build $(GOFLAGS) $(PKG)
	@$(call in_nested,$(GO) build $(GOFLAGS) $(PKG))

## test: Run all tests in the root module and every nested module
test:
	$(GO) test $(GOFLAGS) -race -count=1 $(PKG)
	@$(call in_nested,$(GO) test $(GOFLAGS) -race -count=1 $(PKG))

## lint: Run golangci-lint for the root module and every nested module
lint:
	$(GOLANGCI_LINT) run $(PKG)
	@$(call in_nested,$(GOLANGCI_LINT) run $(PKG))

## fmt: Format all Go files
fmt:
	$(GO) fmt $(PKG)

## vet: Run go vet for the root module and every nested module
vet:
	$(GO) vet $(PKG)
	@$(call in_nested,$(GO) vet $(PKG))

## bench: Run benchmarks
bench:
	$(GO) test $(GOFLAGS) -bench=. -benchmem $(PKG)

## loadtest: Run HTTP load tests against examples (requires hey)
loadtest:
	bash scripts/loadtest.sh

## cover: Generate coverage report
cover:
	$(GO) test $(GOFLAGS) -race -coverprofile=$(COVERPROFILE) -covermode=atomic $(PKG)
	$(GO) tool cover -html=$(COVERPROFILE) -o coverage.html
	@echo "Coverage report: coverage.html"

## doc: Serve godoc locally on port 6060
doc:
	@echo "Documentation at http://localhost:6060/pkg/github.com/credo-go/credo/"
	godoc -http=:6060

## generate: Run go generate
generate:
	$(GO) generate $(PKG)

## check: Run all quality gates (vet + lint + test + bench)
check:
	@echo "=== vet ==="
	$(MAKE) vet
	@echo "=== lint ==="
	$(MAKE) lint
	@echo "=== test ==="
	$(MAKE) test
	@echo "=== bench ==="
	$(GO) test $(GOFLAGS) -bench=. -benchmem -run='^$$' $(PKG)
	@echo "=== all checks passed ==="

## clean: Remove build artifacts
clean:
	$(GO) clean
	rm -f $(COVERPROFILE) coverage.html

## help: Show this help
help:
	@echo "Available targets:"
	@grep -E '^## ' $(MAKEFILE_LIST) | sed 's/## /  /'
