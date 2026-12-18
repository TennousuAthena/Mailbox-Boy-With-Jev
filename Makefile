BINARY  := bin/mailbox-labeler
PKG     := ./cmd/mailbox-labeler

.PHONY: all build install test test-race vet fmt check clean

all: check build

build:
	@mkdir -p $(dir $(BINARY))
	go build -trimpath -o $(BINARY) $(PKG)

install:
	go install $(PKG)

test:
	go test -count=1 ./...

test-race:
	go test -race -count=1 ./...

vet:
	go vet ./...

fmt:
	gofmt -w .

check: vet test-race

clean:
	rm -rf bin/ mailbox-labeler coverage.out
