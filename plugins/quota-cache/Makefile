SHELL := /bin/bash
VERSION ?= 0.12.0
.PHONY: ci build fmt-check test race vet
fmt-check:
	@files="$$(gofmt -l .)" || exit $$?; \
	test -z "$$files" || { printf 'Run gofmt on:\n%s\n' "$$files" >&2; exit 1; }
vet:
	go vet ./...
test:
	go test ./...
race:
	CGO_ENABLED=1 go test -race ./...
ci: fmt-check vet race build
build:
	mkdir -p dist
	CGO_ENABLED=1 go build -trimpath -buildmode=c-shared -ldflags "-X github.com/NoorChasib/cpa-plugins/plugins/quota-cache/internal/plugin.Version=$(VERSION)" -o dist/quota-cache.so .
