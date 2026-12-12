# Makefile for the go-x multi-module repository.
#
# Every per-module target works across all library modules listed in
# modules.json and accepts MODULE=<name> to target a single one.
# Run `make help` for the list of targets.

SHELL := /usr/bin/env bash
.SHELLFLAGS := -eu -o pipefail -c
.DEFAULT_GOAL := help
MAKEFLAGS += --no-print-directory

ROOT := $(abspath $(dir $(lastword $(MAKEFILE_LIST))))
BIN  := $(ROOT)/.bin
export PATH := $(BIN):$(PATH)

# gox is the repo automation CLI (scripts/cmd/gox); rebuilt when its sources change.
GOX     := $(BIN)/gox
GOX_SRC := $(shell find scripts -name '*.go' -not -path 'scripts/tools/*') scripts/go.mod scripts/go.sum

# MODE selects how modules resolve their siblings:
#   workspace  (default) the generated go.work: everything at HEAD together;
#   isolated   GOWORK=off: each module against the versions in its go.mod,
#              which is what consumers get.
MODE ?= workspace
ifeq ($(MODE),workspace)
GOWORK_ENV := GOWORK=$(ROOT)/go.work
WORK_DEP   := work
else ifeq ($(MODE),isolated)
GOWORK_ENV := GOWORK=off
WORK_DEP   :=
else
$(error MODE must be "workspace" or "isolated", got "$(MODE)")
endif

FUZZTIME  ?= 30s
TESTFLAGS ?=

# each runs $(2) inside every selected module directory ($$m is its name).
# MODULE=<name>[,<name>] narrows the selection; unknown names fail.
define each
	@mods="$$($(GOX) modules $(if $(MODULE),--only $(MODULE)))"; \
	for m in $$mods; do \
		echo "==> $(1) $$m"; \
		(cd "$(ROOT)/$$m" && $(2)); \
	done
endef

# Pinned tools: each lives in its own module under scripts/tools/<name> so
# their dependency graphs never interfere. Binaries are installed into .bin/.
TOOLS := $(notdir $(wildcard scripts/tools/*))

##@ General

.PHONY: help
help: ## Show this help.
	@awk 'BEGIN {FS = ":.*##"; printf "Usage: make \033[36m<target>\033[0m [MODULE=<name>]\n"} \
		/^[a-zA-Z0-9_-]+:.*?##/ { printf "  \033[36m%-16s\033[0m%s\n", $$1, $$2 } \
		/^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) }' $(MAKEFILE_LIST)

##@ Workspace

.PHONY: work
work: $(GOX) ## Generate go.work for local development (never committed).
	@$(GOX) work

.PHONY: modules
modules: $(GOX) ## List library modules.
	@$(GOX) modules

##@ Build and test

.PHONY: build
build: $(GOX) $(WORK_DEP) ## Build every package.
	$(call each,build,$(GOWORK_ENV) go build ./...)

.PHONY: vet
vet: $(GOX) $(WORK_DEP) ## Run go vet.
	$(call each,vet,$(GOWORK_ENV) go vet ./...)

.PHONY: test
test: $(GOX) $(WORK_DEP) ## Run tests with -race (MODE=workspace|isolated, TESTFLAGS=...).
	$(call each,test,$(GOWORK_ENV) go test -race -shuffle=on $(TESTFLAGS) ./...)

.PHONY: cover
cover: $(GOX) $(WORK_DEP) ## Run tests with coverage; profiles go to coverage/<module>.out.
	@mkdir -p coverage
	$(call each,cover,$(GOWORK_ENV) go test -race -covermode=atomic -coverprofile="$(ROOT)/coverage/$$m.out" ./... && go tool cover -func="$(ROOT)/coverage/$$m.out" | tail -n 1)

.PHONY: bench
bench: $(GOX) $(WORK_DEP) ## Run benchmarks.
	$(call each,bench,$(GOWORK_ENV) go test -run='^$$' -bench=. -benchmem ./...)

.PHONY: fuzz
fuzz: $(GOX) $(WORK_DEP) ## Run every fuzz target for FUZZTIME (default 30s) each.
	$(call each,fuzz,for pkg in $$($(GOWORK_ENV) go list ./...); do \
		for fn in $$($(GOWORK_ENV) go test -list '^Fuzz' "$$pkg" | grep '^Fuzz' || true); do \
			echo "--> $$pkg $$fn"; \
			$(GOWORK_ENV) go test -run='^$$' -fuzz="^$$fn$$" -fuzztime=$(FUZZTIME) "$$pkg"; \
		done; \
	done)

.PHONY: tidy
tidy: $(GOX) ## Run go mod tidy.
	$(call each,tidy,GOWORK=off go mod tidy)

.PHONY: tidy-check
tidy-check: $(GOX) ## Fail if go mod tidy would change anything.
	$(call each,tidy-check,GOWORK=off go mod tidy -diff)

.PHONY: vuln
vuln: $(GOX) $(BIN)/govulncheck $(WORK_DEP) ## Scan for known vulnerabilities (govulncheck).
	$(call each,vuln,$(GOWORK_ENV) govulncheck ./...)

##@ Repository checks

.PHONY: structure
structure: $(GOX) ## Check layout, tiers, cycles, naming and registries.
	@$(GOX) check-structure

.PHONY: gen
gen: $(GOX) ## Regenerate the README module table and docs module pages.
	@$(GOX) gen

.PHONY: gen-check
gen-check: $(GOX) ## Fail if generated files are out of date.
	@$(GOX) gen --check

.PHONY: scripts-check
scripts-check: ## Vet, test and tidy-check the automation module (scripts/).
	@echo "==> scripts"
	@cd scripts && GOWORK=off go mod tidy -diff && GOWORK=off go vet ./... && GOWORK=off go test -race ./...

##@ Tooling

.PHONY: tools
tools: $(addprefix $(BIN)/,$(TOOLS)) ## Install pinned tools into .bin/.

$(BIN)/%: scripts/tools/%/go.mod scripts/tools/%/go.sum
	@echo "==> installing $*"
	@cd scripts/tools/$* && GOWORK=off GOBIN=$(BIN) go install tool
	@touch $@

$(GOX): $(GOX_SRC)
	@cd scripts && GOWORK=off go build -o $(GOX) ./cmd/gox

.PHONY: clean
clean: ## Remove generated files (.bin, go.work, coverage, docs output).
	rm -rf $(BIN) go.work go.work.sum coverage docs/public docs/resources/_gen
