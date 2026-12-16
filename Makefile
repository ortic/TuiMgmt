VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: build build-all test lint run clean

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/tuimgmt ./cmd/tuimgmt

build-all:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/tuimgmt-linux-amd64 ./cmd/tuimgmt
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/tuimgmt-linux-arm64 ./cmd/tuimgmt

test:
	go test ./...

lint:
	go vet ./...
	test -z "$$(gofmt -l .)"

# Development: no root/OS checks, dry run.
run: build
	./bin/tuimgmt --dev

clean:
	rm -rf bin
