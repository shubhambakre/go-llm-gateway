.PHONY: build run test lint clean

build:
	go build -o bin/gateway ./...

run:
	go run main.go

test:
	go test ./... -v -race

lint:
	go vet ./...

clean:
	rm -rf bin/
