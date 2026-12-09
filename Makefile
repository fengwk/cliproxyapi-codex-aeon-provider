PLUGIN := cliproxyapi-codex-aeon-provider
VERSION ?= $(patsubst v%,%,$(shell git describe --tags --exact-match --match 'v[0-9]*' 2>/dev/null || echo 0.0.0-dev))
export VERSION
GOOS := $(shell go env GOOS)
GOARCH := $(shell go env GOARCH)
EXT := so
ifeq ($(GOOS),darwin)
EXT := dylib
endif
ifeq ($(GOOS),windows)
EXT := dll
endif

DIR := dist/$(GOOS)/$(GOARCH)
LIB := $(DIR)/$(PLUGIN).$(EXT)
.PHONY: build test smoke package
build:
	@mkdir -p "$(DIR)"
	CGO_ENABLED=1 go build -trimpath -ldflags="-s -w -X 'github.com/fengwk/cliproxyapi-codex-aeon-provider/internal/provider.Version=$(VERSION)'" -buildmode=c-shared -o "$(LIB)" .
	@rm -f "$(DIR)/$(PLUGIN).h"

package: build
	python3 scripts/package.py

test:
	go test ./...

smoke: build
	@test -n "$(CPA_BINARY)" || (echo "set CPA_BINARY to the absolute path of the CPA v8.1.19 binary"; exit 1)
	CPA_BINARY="$(CPA_BINARY)" AEON_PLUGIN="$(abspath $(LIB))" go test -tags=integration -count=1 -v ./tests/integration
