.PHONY: build test vet install release clean

VERSION ?= $(shell cat internal/version/VERSION)
LDFLAGS := -s -w -X github.com/beint-no/gamal/internal/version.Version=$(VERSION)

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o gamal ./cmd/gamal

test:
	go test ./...

vet:
	go vet ./...

install: build
	install -d -m 0755 "$$HOME/.local/bin"
	install -m 0755 gamal "$$HOME/.local/bin/gamal"

# Publishes the Linux binary and its checksum as GitHub release v$(VERSION).
release: test
	rm -rf dist && mkdir dist
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/gamal-linux-amd64 ./cmd/gamal
	cd dist && shasum -a 256 gamal-linux-amd64 > gamal-linux-amd64.sha256
	gh release create v$(VERSION) --target main --title "Gamal $(VERSION)" --generate-notes dist/gamal-linux-amd64 dist/gamal-linux-amd64.sha256

clean:
	rm -f gamal
	rm -rf dist
