VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)

.PHONY: build dist test vet fmt check install uninstall clean

# build puts gh-assistant in the repository root, where `gh extension install .` expects it.
build:
	go build -trimpath -ldflags "-X main.version=$(VERSION)" -o gh-assistant ./cmd/gh-assistant

# dist builds release binaries for darwin/linux amd64/arm64 in dist/<os>-<arch>.
dist:
	script/build.sh $(VERSION)

test:
	go test ./...

vet:
	go vet ./...

fmt:
	@test -z "$$(gofmt -l .)" || (gofmt -l .; exit 1)

check: fmt vet test

# install links this checkout as the `gh assistant` extension.
install: build
	gh extension install .

uninstall:
	gh extension remove assistant

clean:
	rm -rf gh-assistant dist
