# Makefile for the go-x multi-module repository.
#
# Every per-module target works across all library modules listed in
# modules.json plus the example modules under examples/, and accepts
# MODULE=<name> (MODULE=examples/<name> for an example) to target one.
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
GOX_SRC := $(shell find scripts \( -name '*.go' -o -name '*.tmpl' \) -not -path 'scripts/tools/*') scripts/go.mod scripts/go.sum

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
# MODULE=<name>[,<name>] narrows the selection; unknown names fail. Every
# module runs even when an earlier one fails; the target then fails and
# names them (a plain for loop would only report the last module's status).
define each
	@mods="$$($(GOX) modules --examples $(if $(MODULE),--only $(MODULE)))" || exit 1; \
	failed=""; \
	for m in $$mods; do \
		echo "==> $(1) $$m"; \
		(cd "$(ROOT)/$$m" && $(2)) || failed="$$failed $$m"; \
	done; \
	if [ -n "$$failed" ]; then echo "$(1) failed in:$$failed" >&2; exit 1; fi
endef

# Linters run outside Go: pinned here and fetched on demand.
MARKDOWNLINT_VERSION := 0.24.2
YAMLLINT_VERSION     := 1.38.0
MARKDOWNLINT := npx --yes markdownlint-cli2@$(MARKDOWNLINT_VERSION)
YAMLLINT     := uvx yamllint==$(YAMLLINT_VERSION)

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
work: $(GOX) ## Generate go.work (library modules and examples) for local development; never committed.
	@$(GOX) work

.PHONY: modules
modules: $(GOX) ## List library modules; EXAMPLES=1 also lists the examples.
	@$(GOX) modules $(if $(EXAMPLES),--examples)

##@ Build and test

.PHONY: build
build: $(GOX) $(WORK_DEP) ## Build every package.
	$(call each,build,$(GOWORK_ENV) go build -o /dev/null ./...)

.PHONY: vet
vet: $(GOX) $(WORK_DEP) ## Run go vet.
	$(call each,vet,$(GOWORK_ENV) go vet ./...)

.PHONY: test
test: $(GOX) $(WORK_DEP) ## Run tests with -race (MODE=workspace|isolated, TESTFLAGS=...).
	$(call each,test,$(GOWORK_ENV) go test -race -shuffle=on $(TESTFLAGS) ./...)

.PHONY: cover
cover: $(GOX) $(WORK_DEP) ## Run tests with coverage; profiles go to coverage/<module>.out ("/" in names becomes "-").
	@mkdir -p coverage
	$(call each,cover,out="$(ROOT)/coverage/$${m//\//-}.out" && $(GOWORK_ENV) go test -race -covermode=atomic -coverprofile="$$out" ./... && go tool cover -func="$$out" | tail -n 1)

.PHONY: bench
bench: $(GOX) $(WORK_DEP) ## Run benchmarks.
	$(call each,bench,$(GOWORK_ENV) go test -run='^$$' -bench=. -benchmem ./...)

.PHONY: integration
integration: $(GOX) $(WORK_DEP) ## Run opt-in integration suites; a skipped test fails (MODULE=, SUITE=, DATAPLANE=, RACE=1; needs Docker).
	@$(GOWORK_ENV) $(GOX) integration $(if $(MODULE),--module $(MODULE)) $(if $(SUITE),--suite $(SUITE)) $(if $(DATAPLANE),--dataplane $(DATAPLANE)) $(if $(RACE),--race) $(if $(SUMMARY),--summary "$(SUMMARY)")

.PHONY: fuzz
fuzz: $(GOX) $(WORK_DEP) ## Run every fuzz target for FUZZTIME (default 30s) each.
	$(call each,fuzz,for pkg in $$($(GOWORK_ENV) go list ./...); do \
		for fn in $$($(GOWORK_ENV) go test -list '^Fuzz' "$$pkg" | grep '^Fuzz' || true); do \
			echo "--> $$pkg $$fn"; \
			$(GOWORK_ENV) go test -run='^$$' -fuzz="^$$fn$$" -fuzztime=$(FUZZTIME) "$$pkg" || exit 1; \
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

##@ Format and lint

.PHONY: fmt
fmt: $(GOX) $(BIN)/golangci-lint ## Format Go code (gofumpt + gci import groups).
	$(call each,fmt,GOWORK=off golangci-lint fmt ./...)
	@cd scripts && GOWORK=off golangci-lint fmt ./...

.PHONY: fmt-check
fmt-check: $(GOX) $(BIN)/golangci-lint ## Fail if any Go file is not formatted.
	$(call each,fmt-check,GOWORK=off golangci-lint fmt --diff ./...)
	@cd scripts && GOWORK=off golangci-lint fmt --diff ./...

.PHONY: lint
lint: lint-go lint-meta ## Run every linter (Go, workflows, Markdown, YAML).

.PHONY: lint-go
lint-go: $(GOX) $(BIN)/golangci-lint $(WORK_DEP) ## Run golangci-lint on every module and scripts/.
	$(call each,lint,$(GOWORK_ENV) golangci-lint run ./...)
	@if [ -z "$(MODULE)" ]; then echo "==> lint scripts"; cd scripts && GOWORK=off golangci-lint run ./...; fi

.PHONY: lint-meta
lint-meta: lint-actions lint-md lint-yaml ## Lint workflows, Markdown and YAML.

.PHONY: lint-actions
lint-actions: $(BIN)/actionlint ## Lint GitHub Actions workflows.
	@if compgen -G ".github/workflows/*.yml" >/dev/null; then actionlint; else echo "no workflows"; fi

.PHONY: lint-md
lint-md: ## Lint Markdown (markdownlint-cli2 via npx).
	@$(MARKDOWNLINT)

.PHONY: lint-yaml
lint-yaml: ## Lint YAML (yamllint via uvx).
	@$(YAMLLINT) --strict .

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
scripts-check: $(BIN)/apidiff $(BIN)/golangci-lint ## Vet, test and tidy-check the automation module (scripts/).
	@echo "==> scripts"
	@cd scripts && GOWORK=off go mod tidy -diff && GOWORK=off go vet ./... && GOWORK=off go test -race ./...
	@for d in scripts/tools/*/; do (cd "$$d" && GOWORK=off go mod tidy -diff) || exit 1; done

.PHONY: check
fix: ## Apply every automatic fix: go mod tidy, formatting, generated files.
	@$(MAKE) tidy fmt
	@$(MAKE) gen

.PHONY: fix
check: ## Run everything CI runs (MODULE= narrows the module checks).
	@$(MAKE) structure gen-check fmt-check
	@$(MAKE) lint
	@$(MAKE) tidy-check vet
	@$(MAKE) test MODE=workspace
	@$(MAKE) test MODE=isolated
	@$(MAKE) vuln
	@if [ -z "$(MODULE)" ]; then $(MAKE) scripts-check docs-build; fi

##@ Git hooks

.PHONY: hooks-install
hooks-install: $(BIN)/lefthook $(BIN)/golangci-lint $(GOX) ## Install the optional git hooks (lefthook.yml).
	@lefthook install

.PHONY: hooks-uninstall
hooks-uninstall: $(BIN)/lefthook ## Remove the optional git hooks.
	@lefthook uninstall

##@ Documentation

HUGO_FLAGS ?=

.PHONY: docs-build
docs-build: $(BIN)/hugo gen-check ## Build the docs site into docs/public (fails on broken links).
	@# Hugo downloads the Hextra theme module into its cache dir. A shared,
	@# persistent cache can end up with a half-populated theme (no config, no
	@# layouts), which fails the build or, worse, renders it without the theme.
	@# Every build therefore gets a private cache and downloads the pinned
	@# module again (go.sum verifies it).
	@cache=$$(mktemp -d) && trap 'chmod -R u+w "$$cache"; rm -rf "$$cache"' EXIT && \
		cd docs && GOWORK=off HUGO_CACHEDIR="$$cache" hugo build --gc --minify --cleanDestinationDir --panicOnWarning $(HUGO_FLAGS)

.PHONY: docs-serve
docs-serve: $(BIN)/hugo ## Serve the docs site locally with live reload.
	@cd docs && GOWORK=off hugo server --disableFastRender $(HUGO_FLAGS)

##@ Modules and releases

.PHONY: new-module
new-module: $(GOX) ## Scaffold a module: NAME=<name> TIER=<foundation|feature> DESC="<one line>".
	@$(GOX) new-module --name "$(NAME)" --tier "$(TIER)" --desc "$(DESC)"
	@$(MAKE) tidy work MODULE="$(NAME)"
	@$(MAKE) check MODULE="$(NAME)"

.PHONY: apidiff
apidiff: $(GOX) $(BIN)/apidiff ## Compare module APIs with their latest release tag.
	@$(GOX) apidiff $(if $(MODULE),--only $(MODULE))

.PHONY: patchcov
patchcov: $(GOX) cover ## Coverage of lines changed since BASE (default origin/main).
	@$(GOX) patchcov --base "$(or $(BASE),origin/main)" coverage/*.out

.PHONY: release-check
release-check: $(GOX) $(BIN)/apidiff $(BIN)/golangci-lint ## Check a module is ready to release: MODULE=<name> [VERSION=X.Y.Z].
	@$(GOX) release-check --module "$(MODULE)" $(if $(VERSION),--version $(VERSION))

.PHONY: bump-sibling
bump-sibling: $(GOX) ## Require the latest release of DEP in modules and examples that use it [MODULE=<name>|examples/<name>] [VERSION=vX.Y.Z].
	@$(GOX) bump-sibling --dep "$(DEP)" $(if $(MODULE),--only $(MODULE)) $(if $(VERSION),--version $(VERSION))

##@ Tooling

.PHONY: tools
tools: $(addprefix $(BIN)/,$(TOOLS)) ## Install pinned tools into .bin/.

$(BIN)/%: scripts/tools/%/go.mod scripts/tools/%/go.sum
	@echo "==> installing $*"
	@cd scripts/tools/$* && GOWORK=off GOBIN=$(BIN) go install tool
	@touch $@

.PHONY: gox
gox: $(GOX) ## Build the gox automation CLI into .bin/.

$(GOX): $(GOX_SRC)
	@cd scripts && GOWORK=off go build -o $(GOX) ./cmd/gox

.PHONY: clean
clean: ## Remove generated files (.bin, go.work, coverage, docs output).
	rm -rf $(BIN) go.work go.work.sum coverage docs/public docs/resources/_gen
