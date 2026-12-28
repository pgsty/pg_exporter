#==============================================================#
# File      :   Makefile
# Mtime     :   2026-11-11
# License   :   Apache-2.0 @ https://github.com/pgsty/pg_exporter
# Copyright :   2018-2026  Ruohang Feng / Vonng (rh@vonng.com)
#==============================================================#
VERSION               ?= v1.8.0
DOCKER_REPO           ?= pgsty/pg_exporter
GOLANGCI_LINT_VERSION ?= v2.16.0
BUILD_DATE   := $(shell date '+%Y%m%d%H%M%S')
GIT_BRANCH   := $(shell git rev-parse --abbrev-ref HEAD 2>/dev/null || echo "unknown")
GIT_REVISION := $(shell git rev-parse --short HEAD 2>/dev/null  || echo "HEAD")
LDFLAGS_META := -X 'pg_exporter/exporter.Version=$(VERSION)' \
                -X 'pg_exporter/exporter.Branch=$(GIT_BRANCH)' \
                -X 'pg_exporter/exporter.Revision=$(GIT_REVISION)' \
                -X 'pg_exporter/exporter.BuildDate=$(BUILD_DATE)'
LDFLAGS_STATIC := -s -w -extldflags \"-static\" $(LDFLAGS_META)

# Release Dir
LINUX_AMD_DIR:=dist/$(VERSION)/pg_exporter-$(VERSION).linux-amd64
LINUX_ARM_DIR:=dist/$(VERSION)/pg_exporter-$(VERSION).linux-arm64
DARWIN_AMD_DIR:=dist/$(VERSION)/pg_exporter-$(VERSION).darwin-amd64
DARWIN_ARM_DIR:=dist/$(VERSION)/pg_exporter-$(VERSION).darwin-arm64


###############################################################
#                        Shortcuts                            #
###############################################################
build:
	go build -ldflags "$(LDFLAGS_META)" -o pg_exporter
clean:
	rm -rf pg_exporter
build-darwin-amd64:
	CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build -a -ldflags "$(LDFLAGS_STATIC)" -o "$(PG_EXPORTER_BUILD_PREFIX)pg_exporter"
build-darwin-arm64:
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -a -ldflags "$(LDFLAGS_STATIC)" -o "$(PG_EXPORTER_BUILD_PREFIX)pg_exporter"
build-linux-amd64:
	CGO_ENABLED=0 GOOS=linux  GOARCH=amd64 go build -a -ldflags "$(LDFLAGS_STATIC)" -o "$(PG_EXPORTER_BUILD_PREFIX)pg_exporter"
build-linux-arm64:
	CGO_ENABLED=0 GOOS=linux  GOARCH=arm64 go build -a -ldflags "$(LDFLAGS_STATIC)" -o "$(PG_EXPORTER_BUILD_PREFIX)pg_exporter"

r: release
release: release-linux release-darwin

# Keep the YAML defaults for direct nFPM calls. Pass Make's version via
# nFPM's environment expansion so the value never becomes a sed expression.
define nfpm_package
	sed 's/^version[[:space:]]*:.*/version: "$${PG_EXPORTER_VERSION}"/' package/nfpm-$(1)-$(2).yaml | \
		PG_EXPORTER_VERSION="$(VERSION)" nfpm package --packager $(2) --config - --target "dist/$(VERSION)"
endef

# Stage each binary where nFPM and the archive recipe will pick it up.
# With an empty prefix the standalone commands use ./pg_exporter.
release-linux: linux-amd64 linux-arm64
linux-amd64: export PG_EXPORTER_BUILD_PREFIX := $(LINUX_AMD_DIR)/
linux-amd64:
	rm -rf $(LINUX_AMD_DIR) && mkdir -p $(LINUX_AMD_DIR)
	$(MAKE) build-$@
	$(call nfpm_package,amd64,rpm)
	$(call nfpm_package,amd64,deb)
	cp pg_exporter.yml $(LINUX_AMD_DIR)/pg_exporter.yml
	cp LICENSE $(LINUX_AMD_DIR)/LICENSE
	tar -czf dist/$(VERSION)/pg_exporter-$(VERSION).linux-amd64.tar.gz -C dist/$(VERSION) pg_exporter-$(VERSION).linux-amd64
	rm -rf $(LINUX_AMD_DIR)

linux-arm64: export PG_EXPORTER_BUILD_PREFIX := $(LINUX_ARM_DIR)/
linux-arm64:
	rm -rf $(LINUX_ARM_DIR) && mkdir -p $(LINUX_ARM_DIR)
	$(MAKE) build-$@
	$(call nfpm_package,arm64,rpm)
	$(call nfpm_package,arm64,deb)
	cp pg_exporter.yml $(LINUX_ARM_DIR)/pg_exporter.yml
	cp LICENSE $(LINUX_ARM_DIR)/LICENSE
	tar -czf dist/$(VERSION)/pg_exporter-$(VERSION).linux-arm64.tar.gz -C dist/$(VERSION) pg_exporter-$(VERSION).linux-arm64
	rm -rf $(LINUX_ARM_DIR)

release-darwin: darwin-amd64 darwin-arm64
darwin-amd64: export PG_EXPORTER_BUILD_PREFIX := $(DARWIN_AMD_DIR)/
darwin-amd64:
	rm -rf $(DARWIN_AMD_DIR) && mkdir -p $(DARWIN_AMD_DIR)
	$(MAKE) build-$@
	cp pg_exporter.yml $(DARWIN_AMD_DIR)/pg_exporter.yml
	cp LICENSE $(DARWIN_AMD_DIR)/LICENSE
	tar -czf dist/$(VERSION)/pg_exporter-$(VERSION).darwin-amd64.tar.gz -C dist/$(VERSION) pg_exporter-$(VERSION).darwin-amd64
	rm -rf $(DARWIN_AMD_DIR)

darwin-arm64: export PG_EXPORTER_BUILD_PREFIX := $(DARWIN_ARM_DIR)/
darwin-arm64:
	rm -rf $(DARWIN_ARM_DIR) && mkdir -p $(DARWIN_ARM_DIR)
	$(MAKE) build-$@
	cp pg_exporter.yml $(DARWIN_ARM_DIR)/pg_exporter.yml
	cp LICENSE $(DARWIN_ARM_DIR)/LICENSE
	tar -czf dist/$(VERSION)/pg_exporter-$(VERSION).darwin-arm64.tar.gz -C dist/$(VERSION) pg_exporter-$(VERSION).darwin-arm64
	rm -rf $(DARWIN_ARM_DIR)



###############################################################
#                      Configuration                          #
###############################################################
# generate merged config from separated configuration
conf:
	rm -rf pg_exporter.yml
	LC_ALL=C sh -c 'cat config/*.yml > pg_exporter.yml'

# generate legacy merged config for PostgreSQL 9.1 - 9.6
conf9:
	rm -rf legacy/pg_exporter.yml
	LC_ALL=C sh -c 'cat legacy/config/*.yml > legacy/pg_exporter.yml'

# Backward-compatible alias (deprecated)
conf-pg9: conf9


###############################################################
#                         Release                             #
###############################################################
release-dir:
	mkdir -p dist/$(VERSION)

release-clean:
	rm -rf dist/$(VERSION)

###############################################################
#                      GoReleaser                            #
###############################################################
# Install goreleaser if not present
goreleaser-install:
	@which goreleaser > /dev/null || (echo "Installing goreleaser..." && go install github.com/goreleaser/goreleaser/v2@latest)

# Build snapshot release (without publishing)
goreleaser-snapshot: goreleaser-install
	goreleaser release --snapshot --clean --skip=publish

# Build release locally (without git tag)
goreleaser-build: goreleaser-install
	goreleaser build --snapshot --clean

# Build release locally without snapshot suffix (requires clean git)
goreleaser-local: goreleaser-install
	goreleaser release --clean --skip=publish

# Publish the stable version tagged at HEAD.
goreleaser-release: goreleaser-install
	@tag=$$(git tag --points-at HEAD --sort=-version:refname | awk '/^v[0-9]+\.[0-9]+\.[0-9]+$$/ { print; exit }'); \
	test -n "$$tag" || { echo "Expected a stable vX.Y.Z tag at HEAD" >&2; exit 1; }; \
	GORELEASER_CURRENT_TAG="$$tag" goreleaser release --clean

# Exercise the release build locally.
goreleaser-test-release: goreleaser-snapshot

goreleaser-prod-release: goreleaser-release

# Check goreleaser configuration
goreleaser-check: goreleaser-install
	goreleaser check

# New main release task using goreleaser
release-new: goreleaser-release


# Build a local image from the canonical Dockerfile.
# Multi-architecture release images are built by GoReleaser.
docker: docker-build
docker-build:
	docker build -f Dockerfile \
		--build-arg GOPROXY=$${GOPROXY:-https://proxy.golang.org,direct} \
		--build-arg GOSUMDB=$${GOSUMDB:-sum.golang.org} \
		--build-arg VERSION=$(VERSION) \
		--build-arg BRANCH=$(GIT_BRANCH) \
		--build-arg REVISION=$(GIT_REVISION) \
		--build-arg BUILD_DATE=$(BUILD_DATE) \
		-t $(DOCKER_REPO):$(VERSION)-dev \
		-t $(DOCKER_REPO):dev .

###############################################################
#                         Verify                              #
###############################################################
test:
	go test -race -count=1 ./...
	GODEBUG=httpmuxgo121=1 go test -count=1 ./...

vet:
	go vet ./...

lint:
	@if [ "v$$(golangci-lint version --short 2>/dev/null)" = "$(GOLANGCI_LINT_VERSION)" ]; then \
		golangci-lint run ./...; \
	else \
		go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION) run ./...; \
	fi

check:
	go mod tidy -diff
	LC_ALL=C sh -c 'cat config/*.yml | cmp -s - pg_exporter.yml' || (echo "pg_exporter.yml out of sync with config/; run make conf" >&2; exit 1)
	LC_ALL=C sh -c 'cat legacy/config/*.yml | cmp -s - legacy/pg_exporter.yml' || (echo "legacy/pg_exporter.yml out of sync with legacy/config/; run make conf9" >&2; exit 1)
	$(MAKE) test vet

###############################################################
#                         Develop                             #
###############################################################
install: build
	sudo install -m 0755 pg_exporter /usr/bin/pg_exporter

uninstall:
	sudo rm -rf /usr/bin/pg_exporter

runb:
	./pg_exporter --log.level=info --config=pg_exporter.yml --auto-discovery
run:
	go run main.go --log.level=info --config=pg_exporter.yml --auto-discovery

debug:
	go run main.go --log.level=debug --config=pg_exporter.yml --auto-discovery

curl:
	curl localhost:9630/metrics | grep -v '#' | grep pg_

###############################################################
#                           Docs                              #
###############################################################
HUGO     ?= hugo
OINK_DIR ?= ../oink

docs-dev:
	cd docs && GOWORK=off HUGO_MODULE_WORKSPACE=off HUGO_MODULE_REPLACEMENTS='github.com/pgsty/oink -> $(abspath $(OINK_DIR))' $(HUGO) server --renderToMemory

docs-serve:
	cd docs && GOWORK=off $(HUGO) server --environment production --minify --disableFastRender --disableLiveReload

docs-build:
	cd docs && GOWORK=off $(HUGO) build --minify --cleanDestinationDir

docs-check:
	cd docs && GOWORK=off go mod verify && GOWORK=off $(HUGO) build --minify --cleanDestinationDir --printPathWarnings --printI18nWarnings

.PHONY: build clean build-darwin-amd64 build-darwin-arm64 build-linux-amd64 build-linux-arm64 \
 r release release-darwin release-linux linux-amd64 linux-arm64 darwin-amd64 darwin-arm64 \
 conf conf9 conf-pg9 release-dir release-clean \
 docker docker-build \
 test vet lint check \
 install uninstall runb run debug curl \
 docs-dev docs-serve docs-build docs-check \
 goreleaser-install goreleaser-snapshot goreleaser-build goreleaser-release goreleaser-test-release \
 goreleaser-check release-new goreleaser-local goreleaser-prod-release
