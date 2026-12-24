SHELL := /bin/sh
.DEFAULT_GOAL := check

GO ?= go
PYTHON ?= python3
BUILD_DIR ?= bin
# Use the portable x86-64 baseline even when the local Go toolchain defaults
# to newer CPU instructions. An explicit GOAMD64 environment/make value wins.
GOAMD64 ?= v1
export GOAMD64
TOOLS_VENV := $(CURDIR)/bin/tools-venv
export PATH := $(CURDIR)/bin:$(TOOLS_VENV)/bin:$(CURDIR)/bin/node/node_modules/.bin:$(shell $(GO) env GOPATH)/bin:$(PATH)

include tools/versions.mk

# A literal comma would split the arguments of $(call).
comma := ,

# Propagate package-loading failures; only a genuinely empty module is skipped.
define with_packages
	@set -eu; packages=$$($(GO) list ./...); \
	if [ -z "$$packages" ]; then \
		printf '%s\n' 'SKIP $@: There are no packages in Go yet.'; \
	else \
		$(1); \
	fi
endef

.PHONY: check tools lint-config lint nilaway vuln retracted modules build test test-stress fmt yaml markdown fuzz
.PHONY: check-static check-security tools-go tools-python tools-node
.PHONY: fmt-check fix-check deadcode lint-shell lint-workflows secrets secrets-staged secrets-history vuln-binaries publication-check
.PHONY: privacy-check tools-integration test-integration test-system

check: check-static check-security build test

check-static: lint-config modules fmt-check fix-check lint nilaway deadcode lint-production lint-shell lint-workflows yaml markdown

check-security: publication-check privacy-check vuln retracted vuln-binaries secrets secrets-staged secrets-history

tools: tools-go tools-python tools-node

tools-go:
	GOBIN=$(CURDIR)/bin $(GO) install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_VERSION)
	GOBIN=$(CURDIR)/bin $(GO) install golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)
	GOBIN=$(CURDIR)/bin $(GO) install go.uber.org/nilaway/cmd/nilaway@$(NILAWAY_VERSION)
	GOBIN=$(CURDIR)/bin $(GO) install golang.org/x/tools/cmd/deadcode@$(GOTOOLS_VERSION)
	GOBIN=$(CURDIR)/bin $(GO) install github.com/zricethezav/gitleaks/v8@$(GITLEAKS_VERSION)
	GOBIN=$(CURDIR)/bin $(GO) install github.com/rhysd/actionlint/cmd/actionlint@$(ACTIONLINT_VERSION)
	GOBIN=$(CURDIR)/bin $(GO) install github.com/google/yamlfmt/cmd/yamlfmt@$(YAMLFMT_VERSION)

tools-python:
	$(PYTHON) -m venv "$(TOOLS_VENV)"
	"$(TOOLS_VENV)/bin/python" -m pip install --disable-pip-version-check \
		yamllint==$(YAMLLINT_VERSION) shellcheck-py==$(SHELLCHECK_PY_VERSION)

tools-node:
	npm install --prefix "$(CURDIR)/bin/node" --no-audit --no-fund --save-exact markdownlint-cli@$(MARKDOWNLINT_VERSION)

lint-config:
	golangci-lint config verify

modules:
	$(GO) mod tidy -diff
	$(GO) mod verify

lint:
	$(call with_packages,golangci-lint run ./...)

# Test calls can hide unused declarations and constant arguments.
.PHONY: lint-production
lint-production:
	$(call with_packages,golangci-lint run --tests=false --enable-only=unused$(comma)unparam ./...)

nilaway:
	$(call with_packages,nilaway -include-pkgs=github.com/inode64/virtkeep -exclude-test-files=false ./...)

vuln:
	$(call with_packages,govulncheck -test ./...)

vuln-binaries: build
	$(call with_packages,govulncheck -mode=binary "$(BUILD_DIR)/virtkeep")

# Fail on any required module version its authors retracted. Retraction data comes from each module's
# latest go.mod, so the lookup runs against a scratch copy and never rewrites go.mod or go.sum.
retracted:
	@set -eu; [ -f go.sum ] || { echo 'SKIP $@: The module has no dependencies yet.'; exit 0; }; \
		scratch=$$(mktemp -d); trap 'rm -rf "$$scratch"' 0; \
		cp go.mod go.sum "$$scratch"/; \
		$(GO) list -modfile="$$scratch/go.mod" -mod=mod -m -retracted \
			-f '{{if .Retracted}}{{.Path}} {{.Version}} is retracted: {{join .Retracted "; "}}{{end}}' all \
			> "$$scratch/retracted"; \
		output=$$(sed '/^$$/d' "$$scratch/retracted"); \
		if [ -n "$$output" ]; then printf '%s\n' "$$output" >&2; exit 1; fi

deadcode:
	$(call with_packages,sh tools/check-deadcode.sh)

lint-shell:
	shellcheck --shell=sh tools/check-deadcode.sh tools/test-system.sh
	shellcheck tools/benchmark.sh spikes/*/run.sh

lint-workflows:
	actionlint

secrets:
	gitleaks dir --redact --no-banner --config .gitleaks.toml .

secrets-staged:
	gitleaks git --pre-commit --staged --redact --no-banner --config .gitleaks.toml .

secrets-history:
	gitleaks git --redact --no-banner --config .gitleaks.toml --log-opts=--all .

# Ignoring a path does not remove an already staged file from a future commit.
publication-check:
	@set -eu; paths=$$(git ls-files -- \
		':(top)CODEX_PROMPT.md' ':(top)hosts' ':(top)reports' ':(top)bin' \
		':(top).idea' ':(top).vscode' ':(top).history' ':(top).codex' ':(top).claude' \
		':(top).env' ':(top).env.*' ':(top,exclude).env.example'); \
		if [ -n "$$paths" ]; then \
			printf '%s\n' 'Private files or generated artifacts are staged or tracked:' "$$paths" >&2; \
			exit 1; \
		fi

# The repository is public: no file may name a host, client or address of the operator's fleet. The scan has to
# know the fleet, so it lives in the operator's private repository next to this checkout, which also installs it as a
# pre-push hook; without it, as in CI, the scan is skipped.
PRIVACY_CHECK ?= ../herramientas-proyectos/comprobar-privacidad.py
privacy-check:
	@if [ -f "$(PRIVACY_CHECK)" ]; then $(PYTHON) "$(PRIVACY_CHECK)" .; \
		else echo "privacy-check: no $(PRIVACY_CHECK); fleet-name scan skipped"; fi

build:
	$(call with_packages,CGO_ENABLED=0 $(GO) build -trimpath -o "$(BUILD_DIR)/virtkeep" ./cmd/virtkeep)

test:
	$(call with_packages,mkdir -p bin && $(GO) test -race -shuffle=on -count=1 -timeout=5m -covermode=atomic -coverpkg=./... -coverprofile=bin/coverage.out ./... && $(GO) tool cover -func=bin/coverage.out)

tools-integration:
	GOBIN=$(CURDIR)/bin $(GO) install github.com/restic/rest-server/cmd/rest-server@$(REST_SERVER_VERSION)

# These tests start their own libvirt daemon without root. They need KVM, QEMU, libvirt, FUSE, restic and rest-server.
test-integration:
	$(GO) test -tags=integration -race -count=1 -timeout=5m ./internal/integration

# The same tests with a system daemon, in private namespaces. Only this last step runs as root.
AS_ROOT ?= sudo
test-system: build
	$(GO) test -tags=integration -race -c -o bin/integration.test ./internal/integration
	$(AS_ROOT) env "PATH=$(CURDIR)/bin:$$PATH" "VIRTKEEP_BINARY=$(CURDIR)/bin/virtkeep" "VIRTKEEP_GUEST_IMAGE=$$VIRTKEEP_GUEST_IMAGE" \
		$(CURDIR)/tools/test-system.sh $(CURDIR)/bin/integration.test -test.timeout=5m

test-stress:
	$(call with_packages,$(GO) test -race -shuffle=on -count=20 -timeout=15m ./...)

fmt:
	$(call with_packages,golangci-lint fmt ./...)

fmt-check:
	@set -eu; output=$$(mktemp); trap 'rm -f "$$output"' 0; \
		golangci-lint fmt --diff ./... > "$$output"; \
		cat "$$output"; test ! -s "$$output"

# The analyzers of the installed Go know its newest features before golangci-lint does. The tag adds files to the usual
# ones and leaves none out.
fix-check:
	$(call with_packages,$(GO) fix -diff -tags=integration ./...)

yaml:
	yamlfmt -lint
	yamllint --strict . .yamlfmt

markdown:
	markdownlint --config .markdownlint.yml '**/*.md' --ignore bin --ignore vendor
	$(PYTHON) -I tools/check-links.py

# Example: make fuzz FUZZ_PACKAGE=./internal/parser FUZZ_TARGET=FuzzParse
FUZZ_TIME ?= 30s
fuzz:
	@test -n "$(FUZZ_PACKAGE)" -a -n "$(FUZZ_TARGET)" || { echo 'Set FUZZ_PACKAGE and FUZZ_TARGET.'; exit 2; }
	$(GO) test -race -run='^$$' -fuzz='^$(FUZZ_TARGET)$$' -fuzztime=$(FUZZ_TIME) $(FUZZ_PACKAGE)
