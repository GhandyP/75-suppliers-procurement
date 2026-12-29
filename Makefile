.PHONY: test race vet build run-compare run-alerts clean

BINARY := bin/suppliers-procurement

test:
	go test -v ./...

race:
	go test -race -cover ./...

vet:
	go vet ./...

build:
	go build -o $(BINARY) .

run-compare:
	go run . -mode compare -file testdata/suppliers.json -base-currency USD -as-of 2026-12-29

run-alerts:
	go run . -mode alerts -file testdata/suppliers.json -as-of 2026-12-29

clean:
	rm -rf bin/
