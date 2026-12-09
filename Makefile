PLUGIN := cliproxyapi-codex-aeon-provider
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
	CGO_ENABLED=1 go build -trimpath -ldflags="-s -w" -buildmode=c-shared -o "$(LIB)" .
	@rm -f "$(DIR)/$(PLUGIN).h"

package: build
	python3 scripts/package.py

test:
	go test ./...

smoke: build
	@test -n "$(CPA_BINARY)" || (echo "set CPA_BINARY to the absolute path of the CPA v8.1.19 binary"; exit 1)
	CPA_BINARY="$(CPA_BINARY)" AEON_PLUGIN="$(abspath $(LIB))" go test -tags=integration -count=1 -v ./tests/integration
