GO ?= go
VERSION := $(shell sed -n 's/^version=//p' ../version.txt)

.PHONY: ui build test vet fmt run clean

ui:
	cd ../hajimiUI && npm run build

fmt:
	$(GO) fmt ./...

vet:
	$(GO) vet ./...

test:
	$(GO) test ./...

build:
	$(GO) build -trimpath -ldflags "-s -w -X main.buildVersion=$(VERSION)" -o bin/hajimi ./cmd/hajimi

run: build
	./bin/hajimi

clean:
	rm -rf bin
