# Short names for the commands in AGENTS.md and packaging/.

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse HEAD 2>/dev/null || echo unknown)
DATE    ?= $(shell git log -1 --format=%cI 2>/dev/null || echo unknown)
LDFLAGS  = -s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.date=$(DATE)

.PHONY: build vet test static notices notices-check check release image clean

build: ## the program, as bin/gwaihir
	CGO_ENABLED=0 go build -trimpath -tags timetzdata -ldflags "$(LDFLAGS)" -o bin/gwaihir ./cmd/gwaihir

vet:
	go vet ./...

test: ## with the race detector, which needs a C compiler
	go test -race ./...

static: ## every package builds without cgo
	CGO_ENABLED=0 go build ./...

notices: ## rewrite the library part of THIRD_PARTY_NOTICES.md
	go run ./packaging/notices

notices-check:
	go run ./packaging/notices -check

check: vet test static notices-check

release: ## archives and SHA256SUMS in dist/; publishes nothing
	VERSION=$(VERSION) ./packaging/release.sh

image:
	docker build --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) --build-arg DATE=$(DATE) -t gwaihir:$(VERSION) .

clean:
	rm -rf bin dist
