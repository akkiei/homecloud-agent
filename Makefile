# The module pins its Go toolchain in go.mod. Homebrew's Go defaults to
# GOTOOLCHAIN=local, so allow Go to download the pinned toolchain.
export GOTOOLCHAIN := auto

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: test vet fmt-check check build-windows run

test:
	go test ./...

vet:
	go vet ./...
	GOOS=windows go vet ./...

fmt-check:
	@test -z "$$(gofmt -l .)" || { echo "gofmt needed:"; gofmt -l .; exit 1; }

check: fmt-check vet test

build-windows:
	GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath \
		-ldflags "-H=windowsgui $(LDFLAGS)" -o dist/HomeCloud.exe ./cmd/homecloud

# Runs the agent locally with dev/config.json (git-ignored). -dev-no-auth
# mounts the file API without authentication until M2.
run:
	go run ./cmd/homecloud -config dev/config.json -console -dev-no-auth
