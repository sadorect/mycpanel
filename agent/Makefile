.PHONY: build test vet
build:
	CGO_ENABLED=0 go build -trimpath -o bin/mycpanel-agent ./cmd/mycpanel-agent
	CGO_ENABLED=0 go build -trimpath -o bin/mycpanel-mcp ./cmd/mycpanel-mcp
test:
	go test -race ./...
vet:
	go vet ./...
