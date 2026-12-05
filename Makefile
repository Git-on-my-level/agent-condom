VERSION ?= dev

.PHONY: build test vet check release-dist

build:
	CGO_ENABLED=0 go build -o build/acdm ./cmd/acdm

test:
	go test -race ./...

vet:
	go vet ./...

check: vet test build

release-dist:
	mkdir -p dist/darwin-arm64 dist/linux-amd64
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags '-s -w -X main.version=$(VERSION)' -o dist/darwin-arm64/acdm ./cmd/acdm
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags '-s -w -X main.version=$(VERSION)' -o dist/linux-amd64/acdm ./cmd/acdm
	tar -czf dist/acdm-darwin-arm64.tar.gz -C dist/darwin-arm64 acdm -C ../.. LICENSE
	tar -czf dist/acdm-linux-amd64.tar.gz -C dist/linux-amd64 acdm -C ../.. LICENSE
	cd dist && shasum -a 256 acdm-darwin-arm64.tar.gz acdm-linux-amd64.tar.gz > SHA256SUMS
