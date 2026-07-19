BINARY ?= bubble
CMD_PKG ?= ./cmd/bubble
BIN_DIR ?= ./bin
GO ?= go

.PHONY: help build run test test-race fmt vet tidy clean

help:
	@echo "Available targets:"
	@echo "  make build      - Build the CLI binary"
	@echo "  make run        - Run bubble from source"
	@echo "  make test       - Run unit tests"
	@echo "  make test-race  - Run tests with the race detector"
	@echo "  make fmt        - Format Go code"
	@echo "  make vet        - Run go vet"
	@echo "  make tidy       - Tidy Go module dependencies"
	@echo "  make clean      - Remove built artifacts"

build:
	@mkdir -p $(BIN_DIR)
	$(GO) build -o $(BIN_DIR)/$(BINARY) $(CMD_PKG)

run:
	$(GO) run $(CMD_PKG)

test:
	$(GO) test ./...

test-race:
	$(GO) test -race ./...

fmt:
	$(GO) fmt ./...

vet:
	$(GO) vet ./...

tidy:
	$(GO) mod tidy

clean:
	rm -rf $(BIN_DIR)
