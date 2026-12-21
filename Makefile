VERSION ?= 0.1.0-mvp
COMMIT  ?= dev
DATE    ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.date=$(DATE)

.PHONY: all build test race bench fmt vet release clean

all: fmt vet test build

fmt:
	go fmt ./...

vet:
	go vet ./...

test:
	go test -cover ./...

race:
	go test -race ./...

bench:
	go test -bench=. -benchmem ./...

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/agci ./cmd/agci

release:
	@mkdir -p dist
	CGO_ENABLED=0 GOOS=linux  GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/agci-linux-amd64 ./cmd/agci
	CGO_ENABLED=0 GOOS=linux  GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/agci-linux-arm64 ./cmd/agci
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/agci-darwin-arm64 ./cmd/agci
	tar -czf dist/agci-$(VERSION)-linux-amd64.tar.gz -C dist agci-linux-amd64
	tar -czf dist/agci-$(VERSION)-linux-arm64.tar.gz -C dist agci-linux-arm64
	tar -czf dist/agci-$(VERSION)-darwin-arm64.tar.gz -C dist agci-darwin-arm64
	cd dist && sha256sum agci-$(VERSION)-*.tar.gz agci-linux-* agci-darwin-* > SHA256SUMS

clean:
	rm -rf dist coverage.out
