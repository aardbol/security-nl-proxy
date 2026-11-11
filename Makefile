GO      ?= go
IMAGE   ?= ghcr.io/aardbol/security-nl-proxy
TAG     ?= sha-$(shell git rev-parse --short=12 HEAD)
VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || true)
COMMIT  := $(shell git rev-parse HEAD 2>/dev/null || true)
TREE    := $(shell test -n "$$(git status --porcelain 2>/dev/null)" && echo dirty || echo clean)
ifeq ($(VERSION),)
VERSION := dev
endif
ifeq ($(COMMIT),)
COMMIT := none
endif
LDFLAGS := -s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.treeState=$(TREE)

.PHONY: build test test-norace lint vet fmt fuzz live smoke container-build

build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o bin/proxy ./cmd/proxy

test:
	$(GO) test -race ./...

# For environments without a C toolchain for the race detector.
test-norace:
	$(GO) test ./...

vet:
	$(GO) vet ./...

fmt:
	$(GO) fmt ./...

fuzz:
	$(GO) test ./internal/sanitize/ -run FuzzSanitize -fuzz FuzzSanitize -fuzztime 60s

# Manual check against the live upstream (never in CI).
live:
	SECURITYNL_LIVE=1 $(GO) test ./internal/scrape/ -run TestLiveRealSite -v

# Run locally and curl a real posting through the rewritten URL shape.
smoke: build
	ADDR=:8099 ./bin/proxy & pid=$$!; sleep 1; \
	  curl -sf 'http://localhost:8099/posting/961266/x' -o /dev/null && echo 'smoke OK'; \
	  kill $$pid

container-build:
	buildah bud --platform linux/amd64 \
		--build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) --build-arg TREE_STATE=$(TREE) \
		-t $(IMAGE):$(TAG) .

push-image: container-build
	buildah push $(IMAGE):$(TAG)
