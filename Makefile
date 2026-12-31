VERSION ?= dev
LDFLAGS := -s -w -X main.version=$(VERSION)
ifeq ($(OS),Windows_NT)
	EXT := .exe
else
	EXT :=
endif
BIN := bin/sc-max-api$(EXT)
PROBE_BIN := bin/sc-max-api-probe$(EXT)

.PHONY: build build-linux docker test race vet fmt clean run import probe

build:
	@mkdir -p bin
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN) .
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o $(PROBE_BIN) ./cmd/probe

build-linux:
	@mkdir -p bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/sc-max-api-linux-amd64 .
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/sc-max-api-linux-arm64 .

docker:
	docker build --build-arg VERSION=$(VERSION) -t sc-max-api:$(VERSION) .

test:
	go test -count=1 ./...

race:
	go test -race -count=1 ./...

vet:
	go vet ./...

fmt:
	go fmt ./...

run: build
	./$(BIN)

import: build
	./$(BIN) -import

probe:
	go run ./cmd/probe -usage

clean:
	rm -rf bin
