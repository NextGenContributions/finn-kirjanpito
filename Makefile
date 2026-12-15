APP      := finn-kirjanpito
VERSION  := $(shell cat VERSION 2>/dev/null || echo dev)
LDFLAGS  := -s -w -X main.version=$(VERSION)
DATA_DIR ?= ./tmp-data
PORT     ?= 8080
IMAGE    ?= ghcr.io/nextgencontributions/$(APP)

.PHONY: build run test vet lint fmt check release-check bump-patch bump-minor bump-major docker clean

build:
	CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(APP) ./cmd/$(APP)

run: build
	mkdir -p $(DATA_DIR)
	DATA_DIR=$(DATA_DIR) PORT=$(PORT) ./$(APP)

test:
	go test -race -count=1 ./...

vet:
	go vet ./...

# golangci-lint is built with Go 1.26; pin the toolchain so it can load
# packages compiled by a newer local Go.
LINT_TOOLCHAIN ?= go1.26.1

lint:
	GOTOOLCHAIN=$(LINT_TOOLCHAIN) golangci-lint run ./...

fmt:
	gofmt -s -w .

check: vet lint test

release-check: check

bump-patch:
	./scripts/bump-version.sh patch

bump-minor:
	./scripts/bump-version.sh minor

bump-major:
	./scripts/bump-version.sh major

docker:
	docker build --build-arg VERSION=$(VERSION) -t $(IMAGE):$(VERSION) -t $(IMAGE):latest .

clean:
	rm -f $(APP)
