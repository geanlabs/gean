.PHONY: build clean devnet-pq docker-build fmt generate help lint loc presets spec-pq spectest test

include pins.env

GIT_COMMIT ?= $(shell git rev-parse HEAD 2>/dev/null || echo unknown)
GIT_BRANCH ?= $(shell git rev-parse --abbrev-ref HEAD 2>/dev/null || echo unknown)

help: ## Show this help
	@awk 'BEGIN {FS = ":.*##"; printf "Usage:\n  make \033[36m<target>\033[0m\n"} /^[a-zA-Z0-9_-]+:.*##/ { printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2 } /^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) }' $(MAKEFILE_LIST)

##@ Build

DOCKER_IMAGE ?= ghcr.io/geanlabs/gean
DOCKER_TAG ?= local

build: ## Build bin/gean
	@mkdir -p bin
	go build -o bin/gean ./cmd/gean

docker-build: ## Build the Docker image DOCKER_IMAGE:DOCKER_TAG
	docker build \
		--build-arg GIT_COMMIT=$(GIT_COMMIT) \
		--build-arg GIT_BRANCH=$(GIT_BRANCH) \
		-t $(DOCKER_IMAGE):$(DOCKER_TAG) .

##@ Test

test: ## Run unit tests
	go test ./... -v -count=1

spectest: ## Run the reference tests (make spec-pq, or GEAN_SPEC_TESTS_DIR) and devnet checks
	go test -tags spectests ./testing/spectest/ -count=1 -v

# consensus-specs' CI generates the reference tests for a commit, one tarball per preset, in the
# run pins.env names. Its artifacts expire after 90 days. Each tarball is checked against the
# digest GitHub recorded before it is unpacked.
SPEC_TESTS_STAMP := spectests/.commit-$(CONSENSUS_SPECS_COMMIT)
SPEC_TESTS_API := repos/ethereum/consensus-specs/actions

spec-pq: $(SPEC_TESTS_STAMP) ## Download the reference tests into spectests/ (needs gh)

$(SPEC_TESTS_STAMP):
	@set -e; \
	run=$(SPEC_TESTS_API)/runs/$(CONSENSUS_SPECS_RUN); \
	sha=$$(gh api $$run --jq .head_sha); \
	if [ "$$sha" != "$(CONSENSUS_SPECS_COMMIT)" ]; then \
		echo "run $(CONSENSUS_SPECS_RUN) built $$sha, not $(CONSENSUS_SPECS_COMMIT)" >&2; \
		exit 1; \
	fi; \
	artifacts=$$(gh api $$run/artifacts --paginate \
		--jq '.artifacts[] | "\(.name) \(.id) \(.digest) \(.expired)"'); \
	rm -rf spectests.download; \
	mkdir spectests.download; \
	for preset in minimal mainnet; do \
		artifact=$$(echo "$$artifacts" | grep "^$$preset.tar.gz ") || \
			{ echo "run $(CONSENSUS_SPECS_RUN) has no $$preset.tar.gz" >&2; exit 1; }; \
		if [ "$$(echo "$$artifact" | cut -d' ' -f4)" = true ]; then \
			echo "run $(CONSENSUS_SPECS_RUN)'s $$preset.tar.gz has expired" >&2; \
			exit 1; \
		fi; \
		id=$$(echo "$$artifact" | cut -d' ' -f2); \
		digest=$$(echo "$$artifact" | cut -d' ' -f3); \
		tarball=spectests.download/$$preset.tar.gz; \
		echo "downloading $$preset.tar.gz"; \
		gh api $(SPEC_TESTS_API)/artifacts/$$id/zip > $$tarball; \
		echo "$${digest#sha256:}  $$tarball" | sha256sum --check --quiet; \
		tar -xzf $$tarball -C spectests.download; \
		rm $$tarball; \
	done
	rm -rf spectests
	mv spectests.download/tests spectests
	rm -rf spectests.download
	touch $@

# pq-devnet-3's genesis state, from the ethpandaops/pq-devnets commit pins.env names. It is 13 MB,
# too large to commit; the devnet's config and genesis_validators_root are in
# internal/types/testdata. A stamp names its own pin, so a change to the other pin in pins.env
# downloads nothing.
DEVNET_DIR := devnets/pq-devnet-3
DEVNET_URL := https://raw.githubusercontent.com/ethpandaops/pq-devnets/$(PQ_DEVNET_COMMIT)/network-configs/devnet-3/metadata
DEVNET_STAMP := $(DEVNET_DIR)/.commit-$(PQ_DEVNET_COMMIT)

devnet-pq: $(DEVNET_STAMP) ## Download pq-devnet-3's genesis state into devnets/

$(DEVNET_STAMP):
	@rm -rf $(DEVNET_DIR)
	@curl --fail --silent --show-error --location --create-dirs \
		--output $(DEVNET_DIR)/genesis.ssz $(DEVNET_URL)/genesis.ssz
	@touch $@

##@ Code

# The presets of the forks PQ builds on, copied from the pinned commit so the types' sizes follow
# the pin.
PRESET_FORKS := phase0 altair bellatrix capella deneb electra fulu gloas eip8483 pq
SPECS_URL := https://raw.githubusercontent.com/ethereum/consensus-specs/$(CONSENSUS_SPECS_COMMIT)

# A reference test without its own config.yaml runs with its preset's default config.
presets: ## Copy the pinned consensus-specs presets and default configs into the repo
	@rm -rf internal/types/presets testing/spectest/configs
	@curl --parallel --fail --silent --show-error --location --create-dirs \
		$(foreach preset,minimal mainnet,$(foreach fork,$(PRESET_FORKS), \
			--output internal/types/presets/$(preset)/$(fork).yaml $(SPECS_URL)/presets/$(preset)/$(fork).yaml) \
			--output testing/spectest/configs/$(preset).yaml $(SPECS_URL)/configs/$(preset).yaml)

generate: ## Regenerate the SSZ code from the containers
	go generate ./internal/types/...

lint: ## Run linters; any finding fails
	@command -v golangci-lint >/dev/null || { echo "golangci-lint not found: go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest"; exit 1; }
	go vet -tags spectests ./...
	golangci-lint run ./...

fmt: ## Format Go code
	gofmt -w .

clean: ## Remove build artifacts
	rm -rf bin

loc: ## Count lines of code per package; BASE=<ref> compares with that ref
	@scripts/loc.sh $(BASE)
