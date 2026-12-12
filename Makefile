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

# Pinned tools: each lives in its own module under scripts/tools/<name> so
# their dependency graphs never interfere. Binaries are installed into .bin/.
TOOLS := $(notdir $(wildcard scripts/tools/*))

##@ General

.PHONY: help
help: ## Show this help.
	@awk 'BEGIN {FS = ":.*##"; printf "Usage: make \033[36m<target>\033[0m [MODULE=<name>]\n"} \
		/^[a-zA-Z0-9_-]+:.*?##/ { printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2 } \
		/^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) }' $(MAKEFILE_LIST)

##@ Tooling

.PHONY: tools
tools: $(addprefix $(BIN)/,$(TOOLS)) ## Install pinned tools into .bin/.

$(BIN)/%: scripts/tools/%/go.mod scripts/tools/%/go.sum
	@echo "==> installing $*"
	@cd scripts/tools/$* && GOWORK=off GOBIN=$(BIN) go install tool
	@touch $@

.PHONY: clean
clean: ## Remove generated files (.bin, go.work, coverage, docs output).
	rm -rf $(BIN) go.work go.work.sum coverage docs/public docs/resources/_gen
