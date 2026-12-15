BINARY ?= bubble
CMD_PKG ?= ./cmd/bubble
BIN_DIR ?= ./bin
GO ?= go

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
DATE    ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -X bubble/internal/version.version=$(VERSION) -X bubble/internal/version.commit=$(COMMIT) -X bubble/internal/version.date=$(DATE)

.PHONY: help build run test test-race test-integration test-skill fmt vet tidy clean

help:
	@echo "Available targets:"
	@echo "  make build      - Build the CLI binary"
	@echo "  make run        - Run bubble from source"
	@echo "  make test       - Run unit tests"
	@echo "  make test-race  - Run tests with the race detector"
	@echo "  make test-integration - Run integration tests only"
	@echo "  make test-skill - Run the bubble-handoff patch safety tests"
	@echo "  make fmt        - Format Go code"
	@echo "  make vet        - Run go vet"
	@echo "  make tidy       - Tidy Go module dependencies"
	@echo "  make clean      - Remove built artifacts"

build:
	@mkdir -p $(BIN_DIR)
	$(GO) build -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/$(BINARY) $(CMD_PKG)

run:
	$(GO) run $(CMD_PKG)

test:
	$(GO) test ./...

test-race:
	$(GO) test -race ./...

test-integration:
	BUBBLE_TEST_REAL_VM=1 $(GO) test -tags integration ./tests/integration -run TestIntegration_ -v -timeout 30m

test-skill:
	bash skills/claude/tests/auto-apply.sh

fmt:
	$(GO) fmt ./...

vet:
	$(GO) vet ./...

tidy:
	$(GO) mod tidy

clean:
	rm -rf $(BIN_DIR)
