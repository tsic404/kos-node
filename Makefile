# Local entry points for the node agent. CI runs `lint`, `test` and
# `acceptance`, one step per target; `verify` is the local alias for `lint`.
#
# Nothing here pushes or publishes: the repository is the delivery.

SHELL := /bin/sh
GO ?= go
ENVTEST_K8S_VERSION ?= 1.37.0
ENVTEST_ASSETS ?= $(CURDIR)/bin/envtest
# The release publishes one sha512 sidecar per archive; hosts without coreutils
# can pass SHA512SUM="shasum -a 512".
SHA512SUM ?= sha512sum
PLATFORM := $(shell $(GO) env GOOS)-$(shell $(GO) env GOARCH)
ENVTEST_ARCHIVE := envtest-v$(ENVTEST_K8S_VERSION)-$(PLATFORM).tar.gz
ENVTEST_URL := https://github.com/kubernetes-sigs/controller-tools/releases/download/envtest-v$(ENVTEST_K8S_VERSION)/$(ENVTEST_ARCHIVE)
ENVTEST_STAMP := $(ENVTEST_ASSETS)/.version
# Binaries a usable asset directory must provide; the re-download decision and
# the post-unpack check read this same list, so a partial unpack stays unusable.
ENVTEST_BINARIES := kube-apiserver etcd

.PHONY: all verify fmt-check vet lint test acceptance coverage envtest-version envtest-assets clean

all: verify test

verify: fmt-check vet

fmt-check:
	@unformatted=$$(gofmt -l $$(git ls-files '*.go')); \
	if [ -n "$$unformatted" ]; then \
		echo "gofmt required for:"; echo "$$unformatted"; exit 1; \
	fi

vet:
	$(GO) vet ./...

lint: fmt-check vet

# test runs every package's unit tests, including the migrated NODE-AC/NODE-TC
# scenarios in internal/agent and internal/collector. The collector/agent
# scenarios use an in-memory control plane, so they need no kube-apiserver; only
# the retained ./tests/... suites still require the pinned envtest assets.
test: envtest-assets
	KUBEBUILDER_ASSETS="$(ENVTEST_ASSETS)" $(GO) test ./...

# acceptance runs the retained end-to-end suites under ./tests/... These still
# need the envtest assets: they verify behaviour that only a real control plane
# proves and are kept as integration evidence, not counted as unit coverage.
acceptance: envtest-assets
	KUBEBUILDER_ASSETS="$(ENVTEST_ASSETS)" $(GO) test ./tests/... -count=1 -v

# coverage runs the migrated unit tests and reports the statement coverage of the
# production source: the agent command and the collector/agent packages, with the
# clusterfake test double excluded from the denominator. The profile is
# reproducible with the same command CI runs. The gate judges the exact
# covered / total statement counts read from the profile -- not the per-function
# percentages `go tool cover` rounds to one decimal, which can let a true 79.9x%
# display as 80.0% -- and fails on an empty or corrupt report, an invalid
# threshold, or coverage below the threshold.
PROD_PACKAGES := github.com/tsic404/kos-node/cmd/kos-node,github.com/tsic404/kos-node/internal/agent,github.com/tsic404/kos-node/internal/collector
COVERAGE_THRESHOLD ?= 80
PYTHON ?= python3

coverage:
	$(GO) test ./cmd/... ./internal/agent/... ./internal/collector/... -coverpkg="$(PROD_PACKAGES)" -coverprofile=coverage.out -count=1
	$(GO) tool cover -func=coverage.out > coverage.txt
	@tail -1 coverage.txt
	$(PYTHON) scripts/check_coverage.py coverage.out "$(COVERAGE_THRESHOLD)"
	@rm -f coverage.out coverage.txt

# envtest-version is the only place the pinned control-plane version is written
# down: CI reads it for the cache key, so the two cannot drift apart.
envtest-version:
	@echo $(ENVTEST_K8S_VERSION)

# envtest-assets unpacks the pinned control plane only after the published
# sha512 matches. The stamp is written last, and only once both binaries are
# executable: a failed unpack leaves no ready marker, so the next run re-downloads.
envtest-assets:
	@set -e; \
	has_binaries() { \
		for b in $(ENVTEST_BINARIES); do [ -x "$(ENVTEST_ASSETS)/$$b" ] || return 1; done; \
	}; \
	if [ "$$(cat "$(ENVTEST_STAMP)" 2>/dev/null)" = "$(ENVTEST_K8S_VERSION)" ] && has_binaries; then \
		exit 0; \
	fi; \
	echo "downloading $(ENVTEST_URL)"; \
	tmp=$$(mktemp -d); \
	trap 'rm -rf "$$tmp"' EXIT; \
	curl -fsSL "$(ENVTEST_URL)" -o "$$tmp/$(ENVTEST_ARCHIVE)"; \
	curl -fsSL "$(ENVTEST_URL).sha512" -o "$$tmp/$(ENVTEST_ARCHIVE).sha512"; \
	want=$$(cut -d' ' -f1 "$$tmp/$(ENVTEST_ARCHIVE).sha512"); \
	got=$$($(SHA512SUM) "$$tmp/$(ENVTEST_ARCHIVE)" | cut -d' ' -f1); \
	if [ -z "$$want" ] || [ "$$want" != "$$got" ]; then \
		echo "sha512 mismatch for $(ENVTEST_ARCHIVE)" >&2; \
		exit 1; \
	fi; \
	rm -rf "$(ENVTEST_ASSETS)"; \
	mkdir -p "$(ENVTEST_ASSETS)"; \
	tar -xzf "$$tmp/$(ENVTEST_ARCHIVE)" -C "$(ENVTEST_ASSETS)" --strip-components=2 "controller-tools/envtest"; \
	if ! has_binaries; then \
		echo "envtest assets incomplete: $(ENVTEST_BINARIES) must be executable under $(ENVTEST_ASSETS)" >&2; \
		exit 1; \
	fi; \
	printf '%s\n' "$(ENVTEST_K8S_VERSION)" > "$(ENVTEST_STAMP)"

clean:
	rm -rf bin
