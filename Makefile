.PHONY: build vet test race cover bench demo migrate lint

GO ?= go
PKGS := ./...

build:
	$(GO) build $(PKGS)

vet:
	$(GO) vet $(PKGS)

test:
	$(GO) test $(PKGS)

race:
	$(GO) test -race $(PKGS)

cover:
	$(GO) test -coverprofile=coverage.txt -covermode=atomic $(PKGS)
	$(GO) tool cover -func=coverage.txt | tail -n 20

bench:
	$(GO) test -bench=. -benchmem -run=^$$ $(PKGS)

demo:
	$(GO) run ./cmd/demo

migrate:
	$(GO) run ./cmd/demo migrate

lint:
	gofmt -l .
	$(GO) vet $(PKGS)
