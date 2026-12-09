BINARY      := azure-devops-mcp
CMD         := ./cmd/azure-devops-mcp
VERSION     ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS     := -s -w -X main.version=$(VERSION)
GO          ?= go
DIST        := dist
DEB_ARCH    ?= $(shell dpkg --print-architecture 2>/dev/null || echo amd64)
DEB_VERSION ?=

.PHONY: all build build-linux-amd64 build-linux-arm64 test test-race vet fmt tidy lint clean docker docker-multiarch run-http run-stdio
.PHONY: deb deb-amd64 deb-arm64 deb-all check-deb

all: fmt vet test build

build:
	$(GO) build -trimpath -ldflags "$(LDFLAGS)" -o bin/$(BINARY) $(CMD)
	$(GO) build -trimpath -o bin/azdo-pat ./cmd/azdo-pat

build-linux-amd64:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST)/$(BINARY)-linux-amd64 $(CMD)
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath -o $(DIST)/azdo-pat-linux-amd64 ./cmd/azdo-pat

build-linux-arm64:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST)/$(BINARY)-linux-arm64 $(CMD)
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 $(GO) build -trimpath -o $(DIST)/azdo-pat-linux-arm64 ./cmd/azdo-pat

# Rootless local Debian packages. DEB_VERSION is optional (development version
# by default); use e.g. make deb DEB_VERSION=1.1.0-1 for a release build.
deb:
	GO="$(GO)" sh scripts/build-deb.sh --arch "$(DEB_ARCH)" --version "$(DEB_VERSION)" --output "$(DIST)"

deb-amd64:
	$(MAKE) deb DEB_ARCH=amd64

deb-arm64:
	$(MAKE) deb DEB_ARCH=arm64

deb-all: deb-amd64 deb-arm64

# Check package metadata, ELF architectures, permissions and packaged scripts.
check-deb: deb-all
	python3 scripts/check-deb.py "$(DIST)"/azure-devops-mcp_*.deb

test:
	$(GO) test ./...

test-race:
	$(GO) test -race ./...

vet:
	$(GO) vet ./...

fmt:
	$(GO) fmt ./...

tidy:
	$(GO) mod tidy

lint: vet
	@command -v staticcheck >/dev/null 2>&1 && staticcheck ./... || echo "staticcheck not installed, skipping"

clean:
	rm -rf bin $(DIST)

docker:
	docker build --build-arg VERSION=$(VERSION) -t $(BINARY):$(VERSION) -t $(BINARY):latest .

docker-multiarch:
	docker buildx build --platform linux/amd64,linux/arm64 \
		--build-arg VERSION=$(VERSION) -t $(BINARY):$(VERSION) .

run-http:
	MCP_TRANSPORT=http $(GO) run $(CMD)

run-stdio:
	MCP_TRANSPORT=stdio $(GO) run $(CMD)
