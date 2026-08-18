VERSION ?= 0.1.0-dev
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)

.PHONY: build test lint tidy clean

build:
	CGO_ENABLED=1 go build -ldflags "-X gitlab.local/tools/codereview/internal/version.Version=$(VERSION) -X gitlab.local/tools/codereview/internal/version.Commit=$(COMMIT)" -o bin/crev ./cmd/crev

test:
	go test ./...

lint:
	gofmt -l . && go vet ./...

tidy:
	go mod tidy

clean:
	rm -rf bin
