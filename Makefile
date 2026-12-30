GO ?= go

.PHONY: build test test-race vet fmt run docker-test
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
