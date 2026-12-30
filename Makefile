GO      ?= go
BIN     ?= bin/homelab-monitor
VERSION ?= 0.1.0
LDFLAGS := -s -w -X main.version=$(VERSION)

# Deliberately no -trimpath: a plugin and the core must agree on the hash of
# every shared package, and -trimpath rewrites the recorded file paths, which
# changes that hash. Use the same flags for both.
.PHONY: all build plugins clean run vet fmt linux

all: build

# cgo is required for plugin support in the same binary.
build:
	CGO_ENABLED=1 $(GO) build -ldflags "$(LDFLAGS)" -o $(BIN) ./cmd/homelab-monitor

# Reference plugin. Toolchain, module versions and flags must match the core.
# It lives in its own module so the core's ./... does not try to link a main().
plugins:
	@mkdir -p plugins
	cd examples/echo-module && CGO_ENABLED=1 $(GO) build -buildmode=plugin -o ../../plugins/echo.so .

linux:
	GOOS=linux GOARCH=amd64 CGO_ENABLED=1 $(GO) build -ldflags "$(LDFLAGS)" -o $(BIN)-linux-amd64 ./cmd/homelab-monitor

run: build
	./$(BIN) -config config.json

vet:
	$(GO) vet ./...

fmt:
	$(GO) fmt ./...

clean:
	rm -rf bin plugins
