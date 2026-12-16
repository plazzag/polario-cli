VERSION    ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT     ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
BUILD_DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)

VERSION_PKG := github.com/plazzag/polario-cli/internal/version
LDFLAGS     := -s -w \
	-X $(VERSION_PKG).Version=$(VERSION) \
	-X $(VERSION_PKG).Commit=$(COMMIT) \
	-X $(VERSION_PKG).Date=$(BUILD_DATE)

.PHONY: build test vet release-all clean

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o ./bin/polario ./cmd/polario

test:
	go test -race -count=1 ./...

vet:
	go vet ./...

release-all:
	@mkdir -p dist
	CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/polario_darwin_arm64 ./cmd/polario
	CGO_ENABLED=0 GOOS=darwin  GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/polario_darwin_amd64 ./cmd/polario
	CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/polario_linux_amd64 ./cmd/polario
	CGO_ENABLED=0 GOOS=linux   GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/polario_linux_arm64 ./cmd/polario
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/polario_windows_amd64.exe ./cmd/polario
	@cd dist && if command -v sha256sum >/dev/null 2>&1; then \
		sha256sum polario_* > checksums.txt; \
	else \
		shasum -a 256 polario_* > checksums.txt; \
	fi

clean:
	rm -rf bin dist coverage.out
