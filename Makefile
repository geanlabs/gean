.PHONY: build clean docker-build fmt generate help lean-xmss lint loc presets spec-links spec-tests spectest test

include pins.env

GIT_COMMIT ?= $(shell git rev-parse HEAD 2>/dev/null || echo unknown)
GIT_BRANCH ?= $(shell git rev-parse --abbrev-ref HEAD 2>/dev/null || echo unknown)

help: ## Show this help
	@awk 'BEGIN {FS = ":.*##"; printf "Usage:\n  make \033[36m<target>\033[0m\n"} /^[a-zA-Z0-9_-]+:.*##/ { printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2 } /^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) }' $(MAKEFILE_LIST)

##@ Build

DOCKER_IMAGE ?= ghcr.io/geanlabs/gean
DOCKER_TAG ?= local

LEAN_XMSS := internal/lean/xmss

# leanVM multiplies binary fields with carryless multiplication, which neither architecture has by
# default. Without it, proving is many times slower.
LEAN_XMSS_RUSTFLAGS := $(if $(filter x86_64,$(shell uname -m)),-Ctarget-cpu=haswell,-Ctarget-feature=+aes)

LEAN_XMSS_LIB := $(LEAN_XMSS)/lib/liblean_xmss.a

build: $(LEAN_XMSS_LIB) ## Build bin/gean
	@mkdir -p bin
	go build -o bin/gean ./cmd/gean

lean-xmss: $(LEAN_XMSS_LIB) ## Build lean's signature library, which needs Rust

# The beacon chain's signatures are a Rust library too, and one program cannot hold two copies of
# Rust's runtime. So this one becomes a single object that shows only the functions Go calls. Go
# refuses a library that has LLVM bitcode in it, and does not notice when a library changes, so
# bin/gean goes too.
$(LEAN_XMSS_LIB): $(addprefix $(LEAN_XMSS)/rust/,Cargo.toml Cargo.lock rust-toolchain.toml src/lib.rs)
	cd $(LEAN_XMSS)/rust && RUSTFLAGS="$(LEAN_XMSS_RUSTFLAGS)" cargo build --release --locked
	@mkdir -p $(@D)
	ld -r --whole-archive $(LEAN_XMSS)/rust/target/release/liblean_xmss.a -o $(@D)/lean_xmss.o
	objcopy --wildcard --keep-global-symbol='lean_*' --remove-section=.llvmbc --remove-section=.llvmcmd $(@D)/lean_xmss.o
	rm -f $@ bin/gean
	ar rcs $@ $(@D)/lean_xmss.o
	rm $(@D)/lean_xmss.o

docker-build: ## Build the Docker image DOCKER_IMAGE:DOCKER_TAG
	docker build \
		--build-arg GIT_COMMIT=$(GIT_COMMIT) \
		--build-arg GIT_BRANCH=$(GIT_BRANCH) \
		-t $(DOCKER_IMAGE):$(DOCKER_TAG) .

##@ Test

test: $(LEAN_XMSS_LIB) ## Run unit tests
	go test ./... -v -count=1

spectest: $(LEAN_XMSS_LIB) ## Run the reference tests (make spec-tests, or GEAN_SPEC_TESTS_DIR and GEAN_LEAN_SPEC_TESTS)
	go test -tags spectests ./testing/spectest/ ./testing/spectest/lean -count=1 -v

# The reference tests of the consensus-specs releases pins.env names, one tarball per preset and one
# for what no preset changes, each checked against its pinned digest. A tarball holds every fork's
# tests; only those that gean runs are unpacked.
SPEC_TESTS_STAMP := spectests/.commit-$(CONSENSUS_SPECS_COMMIT)-$(IZAR_SPECS_COMMIT)
SPEC_TESTS_URL := https://github.com/ethereum/consensus-specs/releases/download

# Those of lean, which its spec publishes under a tag that moves.
LEAN_SPEC_TESTS_STAMP := spectests-lean/.sha256-$(LEAN_SPEC_TESTS_SHA256)
LEAN_SPEC_TESTS_URL := https://github.com/leanEthereum/leanSpec/releases/download/latest/fixtures-prod-scheme.tar.gz

spec-tests: $(SPEC_TESTS_STAMP) $(LEAN_SPEC_TESTS_STAMP) ## Download the reference tests into spectests/ and spectests-lean/

$(SPEC_TESTS_STAMP):
	@rm -rf spectests.download
	@mkdir spectests.download
	curl --parallel --fail --silent --show-error --location --retry 3 \
		$(foreach preset,general minimal mainnet,--output spectests.download/$(preset).tar.gz $(SPEC_TESTS_URL)/$(CONSENSUS_SPECS_VERSION)/$(preset).tar.gz) \
		$(foreach preset,minimal mainnet,--output spectests.download/$(preset)-izar.tar.gz $(SPEC_TESTS_URL)/$(IZAR_SPECS_VERSION)/$(preset).tar.gz)
	@cd spectests.download && printf '%s  %s\n' \
		$(CONSENSUS_SPECS_GENERAL_SHA256) general.tar.gz \
		$(CONSENSUS_SPECS_MINIMAL_SHA256) minimal.tar.gz \
		$(CONSENSUS_SPECS_MAINNET_SHA256) mainnet.tar.gz \
		$(IZAR_SPECS_MINIMAL_SHA256) minimal-izar.tar.gz \
		$(IZAR_SPECS_MAINNET_SHA256) mainnet-izar.tar.gz | sha256sum --check --quiet
	@tar -xzf spectests.download/general.tar.gz -C spectests.download tests/general/altair/bls
	@rm spectests.download/general.tar.gz
	@for preset in minimal mainnet; do \
		tar -xzf spectests.download/$$preset.tar.gz -C spectests.download tests/$$preset/fulu tests/$$preset/gloas tests/$$preset/heze || exit 1; \
		tar -xzf spectests.download/$$preset-izar.tar.gz -C spectests.download tests/$$preset/izar || exit 1; \
		rm spectests.download/$$preset.tar.gz spectests.download/$$preset-izar.tar.gz; \
	done
	rm -rf spectests
	mv spectests.download/tests spectests
	rm -rf spectests.download
	touch $@

$(LEAN_SPEC_TESTS_STAMP):
	@rm -rf spectests-lean.download
	@mkdir spectests-lean.download
	curl --fail --silent --show-error --location --retry 3 --output spectests-lean.download/fixtures.tar.gz $(LEAN_SPEC_TESTS_URL)
	@printf '%s  %s\n' $(LEAN_SPEC_TESTS_SHA256) spectests-lean.download/fixtures.tar.gz | sha256sum --check --quiet
	tar -xzf spectests-lean.download/fixtures.tar.gz -C spectests-lean.download fixtures/consensus
	rm -rf spectests-lean
	mv spectests-lean.download/fixtures spectests-lean
	rm -rf spectests-lean.download
	touch $@

SPECS_DIR := specs/consensus-specs-$(CONSENSUS_SPECS_COMMIT)
IZAR_SPECS_DIR := specs/consensus-specs-$(IZAR_SPECS_COMMIT)

specs/consensus-specs-%/.done:
	@mkdir -p specs
	curl --fail --silent --show-error --location --retry 3 --retry-max-time 120 --max-time 120 \
		--output specs/$*.tar.gz https://github.com/ethereum/consensus-specs/archive/$*.tar.gz
	tar -xzf specs/$*.tar.gz -C specs
	@touch $@

spec-links: $(SPECS_DIR)/.done $(IZAR_SPECS_DIR)/.done ## Check that links into the consensus specs lead somewhere
	GEAN_SPECS_DIR=$(CURDIR)/specs CONSENSUS_SPECS_COMMIT=$(CONSENSUS_SPECS_COMMIT) IZAR_SPECS_COMMIT=$(IZAR_SPECS_COMMIT) \
		go test ./testing/speclinks -count=1 -v

##@ Code

# The presets of the forks Izar builds on, copied from the pinned commits so the types' sizes follow
# the pins.
PRESET_FORKS := phase0 altair bellatrix capella deneb electra fulu gloas heze

# A reference test without its own config.yaml runs with its preset's default config, which has values of Izar.
presets: $(SPECS_DIR)/.done $(IZAR_SPECS_DIR)/.done ## Copy the pinned consensus-specs presets and default configs into the repo
	@rm -rf internal/types/presets testing/spectest/configs
	@mkdir -p internal/types/presets/minimal internal/types/presets/mainnet testing/spectest/configs
	@cp $(PRESET_FORKS:%=$(SPECS_DIR)/presets/minimal/%.yaml) $(IZAR_SPECS_DIR)/presets/minimal/izar.yaml internal/types/presets/minimal
	@cp $(PRESET_FORKS:%=$(SPECS_DIR)/presets/mainnet/%.yaml) $(IZAR_SPECS_DIR)/presets/mainnet/izar.yaml internal/types/presets/mainnet
	@cp $(IZAR_SPECS_DIR)/configs/minimal.yaml $(IZAR_SPECS_DIR)/configs/mainnet.yaml testing/spectest/configs

generate: ## Regenerate the SSZ code from the containers
	go generate ./internal/types/... ./internal/lean/types

lint: $(LEAN_XMSS_LIB) ## Run linters; any finding fails
	@command -v golangci-lint >/dev/null || { echo "golangci-lint not found: go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest"; exit 1; }
	go vet -tags spectests,geth,kurtosis,leannode,leannet,replay,hoodi ./...
	golangci-lint run ./...

fmt: ## Format Go code
	gofmt -w .

clean: ## Remove build artifacts
	rm -rf bin $(LEAN_XMSS)/lib $(LEAN_XMSS)/rust/target

loc: ## Count lines of code per package; BASE=<ref> compares with that ref
	@scripts/loc.sh $(BASE)
