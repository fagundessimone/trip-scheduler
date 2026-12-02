.PHONY: run build fmt tidy vet test test-race test-integration postgres postgres-test

run:
	go run ./cmd/api

build:
	go build ./...

fmt:
	go fmt ./...

tidy:
	go mod tidy

vet:
	go vet ./...

test:
	go test ./...

test-race:
	go test -race ./...

test-integration:
	go test -count=1 -v ./internal/httpapi

postgres:
	docker compose up -d --wait postgres

postgres-test:
	docker compose --profile test up -d --wait postgres-test
