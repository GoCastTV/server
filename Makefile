.PHONY: proto test
proto:
	bash scripts/generate-proto.sh

test: proto
	go test -race ./...
	go vet ./...
