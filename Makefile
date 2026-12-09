VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
PLATFORMS := darwin/arm64 darwin/amd64 linux/arm64 linux/amd64
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: build install test vet check amp-check release-dist clean

build:
	CGO_ENABLED=0 go build -trimpath -ldflags '-X main.version=$(VERSION)' -o build/acdm ./cmd/acdm

install:
	go install ./cmd/acdm

test:
	go test -race ./...

vet:
	go vet ./...

check: vet test build

# Same as CI's amp-plugin job; needs Bun 1.4.4 (the bundle is version-pinned) and Go.
amp-check:
	bun contrib/amp/build.ts --check
	bun test contrib/amp/acdm.test.js contrib/amp/parity.test.js

# Cross-compiles every platform in PLATFORMS and writes, under dist/:
#   acdm-<os>-<arch>.tar.gz (acdm, LICENSE, README.md at the archive root)
#   SHA256SUMS
release-dist:
	rm -rf dist
	mkdir -p dist
	@set -eu; \
	for p in $(PLATFORMS); do \
		os=$${p%/*}; arch=$${p#*/}; \
		stage=dist/stage/$$os-$$arch; \
		mkdir -p $$stage; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags '$(LDFLAGS)' -o $$stage/acdm ./cmd/acdm; \
		cp LICENSE README.md $$stage/; \
		tar -czf dist/acdm-$$os-$$arch.tar.gz -C $$stage acdm LICENSE README.md; \
	done
	rm -rf dist/stage
	@cd dist && if command -v shasum >/dev/null 2>&1; then \
		shasum -a 256 *.tar.gz > SHA256SUMS; \
	else \
		sha256sum *.tar.gz > SHA256SUMS; \
	fi
	@cat dist/SHA256SUMS

clean:
	rm -rf build dist
