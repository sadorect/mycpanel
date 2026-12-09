.PHONY: build test vet
build:
	CGO_ENABLED=0 go build -trimpath -o bin/mycpanel-agent ./cmd/mycpanel-agent
test:
	go test -race ./...
vet:
	go vet ./...
