.PHONY: run test vet build tidy

run:
	go run ./cmd/server

test:
	go test -race ./...

vet:
	go vet ./...

build:
	go build -o server ./cmd/server

tidy:
	go mod tidy
