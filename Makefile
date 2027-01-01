GO ?= go

.PHONY: build test test-race vet fmt run docker-test plugin-test
build:
	$(GO) build -trimpath -o bridge .
test:
	$(GO) test ./... -count=1
test-race:
	$(GO) test ./... -count=1 -race
vet:
	$(GO) vet ./...
fmt:
	$(GO) fmt ./...
run: build
	./bridge serve

docker-test:
	sh ./scripts/docker-integration-test.sh

plugin-test:
	node --experimental-strip-types --test opencode/plugins/muse/bridge.test.mjs opencode/plugins/muse/index.test.mjs
