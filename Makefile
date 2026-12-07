# ───────────────────────────────────────────────────────────────────────────────
# Project settings
# ───────────────────────────────────────────────────────────────────────────────
SHELL := /usr/bin/env bash
.DEFAULT_GOAL := help

LIB_NAME            ?= go-observability
GO                  ?= go
GOLANGCI_LINT       ?= golangci-lint
# Tool versions are pinned so generated files do not change with the machine.
MOCKERY             ?= mockery
MOCKERY_PKG         ?= github.com/vektra/mockery/v3@v3.9.2

# Exclude packages (regex passed to grep -Ev). Adjust as needed.
# Excluded: the generated mocks (no tests) and the example service (built, not tested).
EXCLUDE_PKGS_REGEX ?= internal/mocks|examples/

# All packages except excluded ones
PKGS := $(shell $(GO) list ./... | grep -Ev '$(EXCLUDE_PKGS_REGEX)')

# Integration packages (respect exclusions too)
PKGS_INT := $(PKGS)

# Common test flags
TEST_FLAGS       ?= -race -shuffle=on -count=1
COVER_PROFILE    ?= coverage.out
COVER_MODE       ?= atomic
INT_TIMEOUT      ?= 15m

# Containers of the integration tests may take a while to start on CI runners.
export TESTCONTAINERS_RYUK_RECONNECTION_TIMEOUT ?= 5m

# ───────────────────────────────────────────────────────────────────────────────
# Helpers
# ───────────────────────────────────────────────────────────────────────────────
define print-target
	@printf "  \033[36m%-20s\033[0m %s\n" "$(1)" "$(2)"
endef

help: ## Show this help
	@echo "Make targets for $(LIB_NAME):"
	@echo
	$(call print-target,install,           Download deps & install tools)
	$(call print-target,build,             Build every package and the example)
	$(call print-target,fmt,               Format the code)
	$(call print-target,fmt-check,         Fail when the code is not formatted)
	$(call print-target,tidy,              go mod tidy)
	$(call print-target,lint,              Run golangci-lint)
	$(call print-target,mocks,             Generate the mocks with mockery)
	$(call print-target,mocks-check,       Fail when the committed mocks are out of date)
	$(call print-target,test,              Run ALL tests (unit + integration))
	$(call print-target,test-unit,         Run unit tests only, exclude $(EXCLUDE_PKGS_REGEX))
	$(call print-target,test-integration,  Run integration tests (tag: integration))
	$(call print-target,coverage,          Print coverage summary)
	$(call print-target,coverage-html,     Open HTML coverage report)
	$(call print-target,clean,             Clean artifacts)
	$(call print-target,vet,               Run go vet static analysis)
	@echo

# ───────────────────────────────────────────────────────────────────────────────
# Setup / Dev
# ───────────────────────────────────────────────────────────────────────────────
install: ## Download deps & install tools
	$(GO) mod download
	$(GO) install $(MOCKERY_PKG)

build: ## Build every package and the example
	@echo "Building $(LIB_NAME)..."
	$(GO) build ./...

tidy: ## Tidy go.mod/go.sum
	$(GO) mod tidy

lint: ## Run static analysis (golangci-lint)
	$(GOLANGCI_LINT) run

fmt: ## Format the code (gofmt, gofumpt)
	$(GOLANGCI_LINT) fmt

fmt-check: ## Fail when the code is not formatted
	$(GOLANGCI_LINT) fmt --diff

mocks: ## Generate the mocks (.mockery.yml, mockery v3.9.2)
	$(MOCKERY)

mocks-check: mocks ## Fail when the committed mocks are out of date
	@git diff --exit-code -- internal/mocks || (echo "Mocks are out of date: run make mocks and commit them" && exit 1)
	@test -z "$$(git status --porcelain -- internal/mocks)" || (git status --porcelain -- internal/mocks && echo "Mocks are out of date: run make mocks and commit them" && exit 1)

# ───────────────────────────────────────────────────────────────────────────────
# Testing
# ───────────────────────────────────────────────────────────────────────────────

# All tests (unit + integration). Integration tests must be tagged with //go:build integration.
test: ## Run ALL tests (unit + integration)
	@echo "→ Unit tests"
	$(GO) test $(PKGS) $(TEST_FLAGS) -coverprofile=$(COVER_PROFILE) -covermode=$(COVER_MODE)
	@echo "→ Integration tests"
	$(GO) test -tags=integration $(PKGS_INT) $(TEST_FLAGS) -timeout $(INT_TIMEOUT)

test-unit: ## Run ONLY unit tests, exclude $(EXCLUDE_PKGS_REGEX)
	@echo "→ Unit tests (excluding: $(EXCLUDE_PKGS_REGEX))"
	$(GO) test $(PKGS) $(TEST_FLAGS) -coverprofile=$(COVER_PROFILE) -covermode=$(COVER_MODE)

test-integration: ## Run ONLY integration tests (tag: integration): PostgreSQL, Kafka, MongoDB, OTel Collector
	@echo "→ Integration tests"
	$(GO) test -tags=integration $(PKGS_INT) $(TEST_FLAGS) -timeout $(INT_TIMEOUT)

coverage: ## Show coverage summary
	$(GO) tool cover -func=$(COVER_PROFILE)

coverage-html: ## Open HTML coverage report
	$(GO) tool cover -html=$(COVER_PROFILE)

# ───────────────────────────────────────────────────────────────────────────────
# Housekeeping
# ───────────────────────────────────────────────────────────────────────────────
clean: ## Clean coverage artifacts
	rm -f $(COVER_PROFILE)

vet: ## Run go vet static analysis
	$(GO) vet ./...

.PHONY: help install build fmt fmt-check tidy lint mocks mocks-check \
        test test-unit test-integration coverage coverage-html clean vet
