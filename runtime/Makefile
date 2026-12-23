# TideRT Go - Makefile
# Local dev: build for the current platform only.
# Cross-platform releases: use GoReleaser (goreleaser release).

BINARY_DAEMON := tided
# The core, the default harness and the daemon are separate Go modules.
MODULES := . ../harness cmd/tided
BINARY_CLI    := tide
PKG           := github.com/tidert/tidert/runtime
VERSION       := $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
BUILD_DATE    := $(shell date -u +"%Y-%m-%dT%H:%M:%SZ")
LDFLAGS       := -s -w \
                 -X $(PKG)/internal/platform/version.Version=$(VERSION) \
                 -X $(PKG)/internal/platform/version.BuildDate=$(BUILD_DATE)

GOFLAGS       := -trimpath
GO            := go

ifeq ($(OS),Windows_NT)
	EXT := .exe
else
	EXT :=
endif

WORKERS  := tide-worker tide-worker-llm tide-worker-embeddings
SERVICES := tide-background
CHANNELS := bin/channels
ALL_BINS := $(BINARY_DAEMON) $(BINARY_CLI) $(WORKERS) $(SERVICES)
DIST     := dist/tide-$(VERSION)

.PHONY: all
all: tidy build

.PHONY: tidy
tidy:
	$(GO) mod tidy

.PHONY: vendor
vendor:
	$(GO) mod vendor

.PHONY: build
build: build-daemon build-cli build-workers build-services

VOICE_ROOMS ?= 0
OPUS_ROOT ?= $(HOME)/.tide/tools/opus/root
DAEMON_TAGS := treesitter
DAEMON_ENV :=
ifeq ($(VOICE_ROOMS),1)
DAEMON_TAGS += livekit nolibopusfile
DAEMON_ENV := PKG_CONFIG_PATH=$(CURDIR)/scripts/pkgconfig CGO_CFLAGS="-I$(OPUS_ROOT)/usr/include/opus" CGO_LDFLAGS="-L$(OPUS_ROOT)/usr/lib/x86_64-linux-gnu"
endif

.PHONY: build-daemon
build-daemon:
	$(DAEMON_ENV) $(GO) build -C cmd/tided $(GOFLAGS) -tags "$(DAEMON_TAGS)" -ldflags "$(LDFLAGS)" -o $(CURDIR)/bin/$(BINARY_DAEMON)$(EXT) .

.PHONY: build-cli
build-cli:
	$(GO) build -C ../clients/cli $(GOFLAGS) -ldflags "-s -w -X main.version=$(VERSION)" -o $(CURDIR)/bin/$(BINARY_CLI)$(EXT) ./cmd/tide

.PHONY: build-workers
build-workers:
	@for w in $(WORKERS); do \
		$(GO) build $(GOFLAGS) -tags treesitter -ldflags "$(LDFLAGS)" -o bin/$$w$(EXT) ./cmd/$$w || exit 1; \
	done

.PHONY: build-services
build-services:
	@for s in $(SERVICES); do \
		$(GO) build $(GOFLAGS) -tags treesitter -ldflags "$(LDFLAGS)" -o bin/$$s$(EXT) ./cmd/$$s || exit 1; \
	done
	GO="$(GO)" EXT="$(EXT)" scripts/build-channels.sh $(CHANNELS) $(GOFLAGS)

.PHONY: dist
dist: build
	rm -rf $(DIST)
	mkdir -p $(DIST)
	@for b in $(ALL_BINS); do \
		if [ -f "bin/$$b" ]; then cp "bin/$$b" "$(DIST)/"; \
		elif [ -f "bin/$$b$(EXT)" ]; then cp "bin/$$b$(EXT)" "$(DIST)/"; \
		else echo "missing bin/$$b"; exit 1; fi; \
	done
	cp -r $(CHANNELS) $(DIST)/
	cp config.example.yaml ../README.md ../LICENSE ../LICENSE_EE.md ../LICENSING.md ../NOTICE $(DIST)/
	@echo "Bundle ready: $(DIST)/ — deploy this whole folder"

.PHONY: run
run: build-daemon build-workers build-services
	./bin/$(BINARY_DAEMON)$(EXT)

.PHONY: test
test:
	for m in $(MODULES); do $(GO) test -C $$m -race -cover ./... || exit 1; done

.PHONY: test-coverage
test-coverage:
	$(GO) test -race -coverprofile=coverage.txt -covermode=atomic ./...
	$(GO) tool cover -html=coverage.txt -o coverage.html

.PHONY: lint
lint:
	for m in $(MODULES); do $(GO) vet -C $$m ./... || exit 1; done
	@which golangci-lint > /dev/null && golangci-lint run || echo "golangci-lint not installed"

.PHONY: clean
clean:
	rm -rf bin/ dist/ coverage.txt coverage.html

.PHONY: install-tools
install-tools:
	$(GO) install github.com/golangci/golangci-lint/cmd/golangci-lint@latest

.PHONY: docker-build
docker-build:
	docker build -f Dockerfile -t tide:$(VERSION) ..

.PHONY: help
.PHONY: bench
bench:
	bash bench/run.sh

help:
	@echo "Available targets:"
	@echo "  build          - Build daemon + CLI + workers + services (current platform)"
	@echo "  build-daemon   - Build daemon only"
	@echo "  build-cli      - Build CLI only"
	@echo "  build-workers  - Build worker binaries"
	@echo "  build-services - Build background + voice services"
	@echo "  dist           - Bundle all binaries + config into dist/ for deployment"
	@echo "  run            - Build and run daemon"
	@echo "  test           - Run tests with race detector"
	@echo "  test-coverage  - Generate coverage report"
	@echo "  bench          - TideRT vs LangGraph, same agent and mock model (bench/README.md)"
	@echo "  lint           - Run vet + golangci-lint"
	@echo "  clean          - Remove build artifacts"

