.PHONY: build proxy test vet install clean

VERSION ?= 0.2.0
LDFLAGS := -s -w -X github.com/beint-no/gamal/internal/version.Version=$(VERSION)

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o gamal ./cmd/gamal

# gamal-proxy for a Linux host. Copy it there and run `gamal-proxy image` to build its Docker image.
proxy:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/gamal-proxy ./cmd/gamal-proxy

test:
	go test ./...

vet:
	go vet ./...

install: build
	install -d -m 0755 "$$HOME/.local/bin"
	install -m 0755 gamal "$$HOME/.local/bin/gamal"

clean:
	rm -f gamal
	rm -rf dist
