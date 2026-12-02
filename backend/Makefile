.PHONY: build generate test test-unit test-integration test-e2e

VERSION ?= $(shell ./scripts/resolve-version.sh)
LDFLAGS ?= -s -w -X main.Version=$(VERSION)

build:
	CGO_ENABLED=0 go build -ldflags="$(LDFLAGS)" -trimpath -o bin/server ./cmd/server

generate:
	go generate ./ent
	go generate ./cmd/server

test:
	go test ./...
	golangci-lint run ./...

test-unit:
	go test -tags=unit ./...

INTEGRATION_PKGS := $(shell grep -rlE '^//(go:build|\+build)[[:space:]].*\bintegration\b' . --include='*_test.go' | xargs -n1 dirname | sort -u)

test-integration:
	@if [ -n "$(INTEGRATION_PKGS)" ]; then \
		echo "Running integration tests in: $(INTEGRATION_PKGS)"; \
		go test -tags=integration $(INTEGRATION_PKGS); \
	else \
		echo "No integration test packages found."; \
	fi

test-e2e:
	./scripts/e2e-test.sh

test-e2e-local:
	go test -tags=e2e -v -timeout=300s ./internal/integration/...
