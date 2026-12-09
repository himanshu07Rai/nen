GO      ?= go
PKG     := ./...
BIN     := bin/nen
HOST_OS := $(shell $(GO) env GOOS)

.PHONY: require-linux fmt vet test compile build check clean

# nen targets Linux only. Every gate depends on this so a macOS checkout can
# never report a false green.
require-linux:
	@test "$(HOST_OS)" = "linux" || { \
		echo "nen is linux-only: go env GOOS is '$(HOST_OS)', expected 'linux'"; \
		echo "run inside Linux (colima ssh) or on the Linux host"; \
		exit 1; }

fmt:
	$(GO) fmt $(PKG)

vet: require-linux
	$(GO) vet $(PKG)

test: require-linux
	$(GO) test -count=1 $(PKG)

# Compiles every package, including cmd/nen; writes no binary.
compile: require-linux
	$(GO) build $(PKG)

build: require-linux
	CGO_ENABLED=0 $(GO) build -trimpath -o $(BIN) ./cmd/nen

check: require-linux fmt vet test compile
	@echo GATES_OK

clean:
	rm -rf bin
