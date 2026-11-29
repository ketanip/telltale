# Telltale dev commands. `make review` is the gate before every PR.
GO_PKGS := ./...

# Release builds (docs/runbooks/release.md). VERSION is stamped into main.version (`telltale version`).
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
RELEASE_TARGETS := linux/amd64 linux/arm64 darwin/arm64 darwin/amd64

.PHONY: release release-go conformance build build-go build-web gen test vet fmt fmt-check lint-web doc-check review run clean

build: build-web build-go           ## build the UI, then the binary

build-go:                           ## static binary in bin/telltale
	CGO_ENABLED=0 go build -trimpath -o bin/telltale ./cmd/telltale

build-web:                          ## Vite production build in web/dist (embedded by web/embed.go)
	cd web && pnpm build

gen:                                ## regenerate web/openapi.json (from the Go API) and the Hey API SDK in web/src/api
	go run ./tools/openapi > web/openapi.json.tmp && mv web/openapi.json.tmp web/openapi.json
	cd web && pnpm gen

test:                               ## Go tests
	go test $(GO_PKGS)

vet:
	go vet $(GO_PKGS)

fmt:
	gofmt -w .

fmt-check:
	@out=$$(gofmt -l .); if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi

lint-web:
	cd web && pnpm lint && pnpm typecheck

doc-check:                          ## records in docs/ are valid and indexes fresh (skipped when docs/ is absent)
	@if [ -d docs ]; then go run ./tools/doc check; else echo "doc-check: no docs/ folder, skipped"; fi

conformance:                        ## live SDK conformance (end-to-end; only when the backend is done)
	TELLTALE_CONFORMANCE_LIVE=1 go test -count=1 -run TestLive -timeout 30m ./test/conformance/

review: fmt-check vet test doc-check lint-web ## run before opening a PR

run: build-go                       ## migrate + run with the example config (http://localhost:7419)
	./bin/telltale migrate --config telltale.example.yml
	./bin/telltale serve --config telltale.example.yml

release: build-web release-go       ## UI, then static binaries for linux/darwin amd64/arm64 + sha256sums.txt in dist/

release-go:                         ## the same without the UI build (web/dist must exist); TARGETS="linux/amd64" for one
	@mkdir -p dist
	@set -e; for t in $(if $(TARGETS),$(TARGETS),$(RELEASE_TARGETS)); do \
		os=$${t%/*}; arch=$${t#*/}; out=dist/telltale-$(VERSION)-$$os-$$arch; \
		echo "build $$out"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o $$out ./cmd/telltale; \
	done
	@cd dist && (sha256sum telltale-* 2>/dev/null || shasum -a 256 telltale-*) > sha256sums.txt && cat sha256sums.txt

clean:
	rm -rf bin dist web/dist
