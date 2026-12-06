# ChimeraLink developer shortcuts. Release builds are done by scripts/build.sh;
# pass extra options through BUILD_FLAGS, e.g.:
#
#   make build BUILD_FLAGS=--skip-tests
#   make build BUILD_FLAGS=--dry-run

GO          ?= go
BUILD_FLAGS ?=
TARGETS     := darwin/arm64 darwin/amd64 linux/amd64 linux/arm64 windows/amd64

.DEFAULT_GOAL := all
.PHONY: all build linux windows quick test test-ui test-ui-e2e test-mac test-blender vet icons run clean help

all: build ## Same as "build"

build: ## Mac app + Linux x64/arm64 into dist/ (scripts/build.sh)
	bash scripts/build.sh $(BUILD_FLAGS)

linux: ## Only the Linux builds (works on Linux too): build.sh --no-mac
	bash scripts/build.sh --no-mac $(BUILD_FLAGS)

windows: ## Also build the untested Windows exe: build.sh --with-windows
	bash scripts/build.sh --with-windows $(BUILD_FLAGS)

quick: ## Build the core for this computer only -> build/chimeralink
	$(GO) build -o build/chimeralink ./cmd/chimeralink

test: ## Run all Go tests with the race detector
	$(GO) test -race ./...

test-ui: ## Web UI unit tests (needs Node)
	node --test web/static/_test/lib.test.mjs

test-ui-e2e: ## Web UI end-to-end tests in headless Chrome against a fake core (about 2 min)
	@mkdir -p build/ui-e2e
	node web/static/_test/e2e.mjs --tmp build/ui-e2e

test-mac: ## macOS menu bar app unit tests (swiftc, nothing is shown on screen)
	bash macos/Tests/run-tests.sh

test-blender: ## Tests with a real Blender: make test-blender BLENDER=/path/to/blender
	@test -n "$(BLENDER)" || { echo "Name Blender's program: make test-blender BLENDER=/Applications/Blender.app/Contents/MacOS/Blender"; exit 2; }
	CHIMERALINK_TEST_BLENDER="$(BLENDER)" $(GO) test -count=1 -run 'Blender' ./blender/ ./internal/app/

vet: ## go vet for every OS/architecture that must compile (CGO disabled)
	@set -e; for t in $(TARGETS); do \
		echo "go vet ./... ($$t)"; \
		GOOS=$${t%/*} GOARCH=$${t#*/} CGO_ENABLED=0 $(GO) vet ./...; \
	done

icons: ## Regenerate the app icons (macOS only)
	swift scripts/make-icons.swift

run: ## Run the core in the foreground with verbose logging
	$(GO) run ./cmd/chimeralink serve --verbose

clean: ## Delete build output and the generated Windows resource file
	rm -rf build dist cmd/chimeralink/*.syso

help: ## List the targets
	@grep -E '^[a-z0-9-]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{ printf "  %-12s %s\n", $$1, $$2 }'
