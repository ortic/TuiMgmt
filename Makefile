VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: build build-all release deb test lint check run clean

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/tuimgmt ./cmd/tuimgmt

build-all:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/tuimgmt-linux-amd64 ./cmd/tuimgmt
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/tuimgmt-linux-arm64 ./cmd/tuimgmt

# Release files: binaries, .deb packages, install.sh + SHA256SUMS in dist/ (VERSION=v1.0.0 make release).
release: clean
	mkdir -p dist
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/tuimgmt-linux-amd64 ./cmd/tuimgmt
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/tuimgmt-linux-arm64 ./cmd/tuimgmt
	cp install.sh dist/
	scripts/mkdeb.sh dist/tuimgmt-linux-amd64 amd64 $(VERSION)
	scripts/mkdeb.sh dist/tuimgmt-linux-arm64 arm64 $(VERSION)
	cd dist && sha256sum tuimgmt-linux-amd64 tuimgmt-linux-arm64 install.sh *.deb > SHA256SUMS

# Only the .deb packages (dist/), from bin/.
deb: build-all
	scripts/mkdeb.sh bin/tuimgmt-linux-amd64 amd64 $(VERSION)
	scripts/mkdeb.sh bin/tuimgmt-linux-arm64 arm64 $(VERSION)

test:
	go test ./...

lint:
	go vet ./...
	test -z "$$(gofmt -l .)"

# Deeper checks (go install honnef.co/go/tools/cmd/staticcheck@latest golang.org/x/vuln/cmd/govulncheck@latest).
check: lint
	staticcheck ./...
	govulncheck ./...

# Development: no root/OS checks, dry run.
run: build
	./bin/tuimgmt --dev

clean:
	rm -rf bin dist
