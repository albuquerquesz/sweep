BINARY  := sweep
PKG     := github.com/albuquerquesz/sweep
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X $(PKG)/internal/cli.Version=$(VERSION)
PREFIX  ?= $(HOME)/.local
BINDIR  ?= $(PREFIX)/bin

export CGO_ENABLED=0

.PHONY: all build test vet fmt lint install uninstall clean golden

all: vet test build

build:
	go build -trimpath -ldflags "$(LDFLAGS)" -o $(BINARY) ./cmd/sweep

test:
	go test ./...

vet:
	go vet ./...

fmt:
	gofmt -w .

lint: vet
	@test -z "$$(gofmt -l .)" || (echo "gofmt needed:"; gofmt -l .; exit 1)

install: build
	install -Dm755 $(BINARY) $(BINDIR)/$(BINARY)
	@echo "installed $(BINDIR)/$(BINARY); next: sweep guard install --dry-run"

uninstall:
	rm -f $(BINDIR)/$(BINARY)

clean:
	rm -f $(BINARY)
	rm -rf dist

# Regenerate the systemd unit golden files (internal/guard/testdata).
golden:
	go test ./internal/guard -update
