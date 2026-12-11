.PHONY: build test bench fuzz soak soak-repro-smoke soak-manifest-init format format-check lint vulncheck clean \
        console-dev console-build console-check build-console build-full license-check \
hooks waf-churn security-gates lifecycle-generate config-contract-generate \
	api-contract-generate askjul-corpus-generate generated-check config-check test-race \
        nginx-corpus-check nginx-migration-e2e

# ── Default ──────────────────────────────────────────────────────────
JUL_VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
JUL_LDFLAGS := -X jul/internal/buildmeta.Version=$(JUL_VERSION)

build:
	go build -ldflags "$(JUL_LDFLAGS)" -o jul ./cmd/jul

test:
	go test ./...

test-full:
	go test -tags "$(FULL_TAGS)" ./...

# Race detector, full tags — mirrors the CI-only `race` job so a contributor
# can reproduce it locally before pushing. ~20-25 min on a modest machine.
test-race:
	go test -race -p 2 -tags "$(FULL_TAGS)" ./...

bench:
	scripts/bench.sh

# Compare benchmark results against docs/benchmarks-baseline.txt using benchstat.
# Install benchstat: go install golang.org/x/perf/cmd/benchstat@latest
# Update the baseline: make bench-compare ARGS=--update-baseline
bench-compare:
	scripts/bench-compare.sh $(ARGS)

fuzz:
	FUZZ_TAGS="$(FULL_TAGS)" scripts/fuzz.sh

# Core NGINX migration corpus: contract, importer assessment/candidate, and
# real-Jul loopback replay. Does not require Docker.
nginx-corpus-check:
	scripts/nginx-corpus-check.sh

# Pinned official NGINX reference runtime. Requires Docker and fails rather than
# silently skipping when the runtime is unavailable.
nginx-migration-e2e:
	REQUIRE_NGINX_E2E=1 scripts/nginx-migration-e2e.sh

# Post-GA soak gate (ADR 0005). Override SOAK_DURATION/SOAK_WORKERS for a longer,
# release-style run, e.g. `SOAK_DURATION=5m SOAK_WORKERS=32 make soak`.
soak:
	scripts/soak.sh

# Soak-reproduction smoke test (JUL-AUD-003): runs the #287 resilience-soak
# reproduction documented in docs/soak-evidence.md at a trivial duration, so a
# stale command line in that document fails the build instead of the next
# 24-hour soak attempt.
soak-repro-smoke:
	FULL_TAGS="$(FULL_TAGS)" scripts/soak-repro-smoke.sh

# Create a dated soak-evidence directory with a pre-filled MANIFEST.md
# (JUL-AUD-018). Usage: `make soak-manifest-init SCOPE=resilience-24h`.
soak-manifest-init:
	scripts/soak-manifest-init.sh "$(SCOPE)"

# WAF reload-churn leak/stability gate (AUX-06). Rebuilds the Coraza/CRS engine
# on a sustained reload churn and asserts flat goroutines + bounded heap. Runs in
# the default `waf`-tagged test lane at 30 cycles; override for a longer soak,
# e.g. `WAF_CHURN_ITERS=500 make waf-churn`.
waf-churn:
	go test -tags waf -run '^TestWAFReloadChurnNoLeak$$' -count=1 -v ./internal/waf/

format:
	gofmt -w .

# Non-mutating formatting gate (matches CI). Fails if any file needs gofmt.
format-check:
	@files=$$(find . -type f -name '*.go' \
		-not -path './.git/*' \
		-not -path './vendor/*' \
		-not -path './internal/admin/ui/node_modules/*' \
		-exec gofmt -l {} +); \
	if [ -n "$$files" ]; then \
		echo "gofmt needed on:"; echo "$$files"; exit 1; \
	fi

lint:
	golangci-lint run

lint-full:
	golangci-lint run --build-tags "$(FULL_TAGS)"

vulncheck:
	govulncheck ./...

vulncheck-full:
	govulncheck -tags "$(FULL_TAGS)" ./...

security-gates:
	scripts/security-gates.sh

# Config-example validation gate (JUL-AUD-002): every root-level,
# scripts/burn-in and examples/ TOML config must still load with `jul check`.
# Reuses a full-tag binary if JUL_BIN is set; otherwise builds one.
config-check:
	FULL_TAGS="$(FULL_TAGS)" scripts/config-check.sh

ci-fast: format-check lint test build license-check

# ── Generated artifacts ──────────────────────────────────────────────
# The Go lifecycle registry (internal/lifecycle/registry.go) is the machine
# authority for configuration lifecycle behavior. docs/config-lifecycle.yaml and
# docs/generated/config-lifecycle.{md,json} are deterministic renderings of it.
# Never hand-edit them; change the registry and regenerate.
lifecycle-generate:
	go generate ./internal/lifecycle

# The configuration contract (internal/configcontract) generates the JSON
# Schema, machine metadata and Markdown reference in docs/generated/ from
# config.SchemaPaths + lifecycle.BuildMetadata + docs/config-value-contract.json.
# Never hand-edit them; change a source and regenerate.
config-contract-generate:
	go generate ./internal/configcontract

# The external API contract (internal/apicontract) generates
# docs/generated/openapi.json from the admin route catalog and the Go DTOs in
# internal/adminapi. Only routes classified external appear in it.
# Never hand-edit it; change a source and regenerate.
api-contract-generate:
	go generate ./internal/apicontract

askjul-corpus-generate:
	python3 scripts/generate-askjul-corpus.py

# Non-mutating drift gate. Fails when a generated artifact does not match what
# its source renders, printing the exact regeneration command.
generated-check:
	go run ./internal/lifecycle/lifecyclegen -out docs -check
	go run ./internal/configcontract/configcontractgen -out docs -check
	go run ./internal/apicontract/apicontractgen -out docs -check
	python3 scripts/generate-askjul-corpus.py --check

# Full-tag Go gates (build, lint, test, vulncheck, license).
# Closest local equivalent to the merge gate; does not cover race, coverage
# floors, platform lanes, frontend, or E2E (those run only in CI).
ci-full: format-check lint-full test-full vulncheck-full build-full license-check

# Extended local gate: ci-full + dedicated security-package gates + go vet +
# docs structural check.
# Covers the most common CI-only failures without requiring CGO, pnpm, or
# external services. See CONTRIBUTING.md for the full exclusion list.
ci-pr: ci-full security-gates
	go vet -tags "$(FULL_TAGS)" ./...
	$(MAKE) generated-check
	$(MAKE) config-check
	python3 scripts/docs-check.py

# Install the repo-managed Git hooks (local CI gate parity, SEQ-08). One command;
# safe to re-run. Uninstall with `git config --unset core.hooksPath`.
hooks:
	git config core.hooksPath .githooks
	@echo "Installed Git hooks (core.hooksPath -> .githooks). Bypass with --no-verify; disable with JUL_SKIP_HOOKS=1."

clean:
	go clean
	rm -f jul bench-results.txt

# ── Console v2 (frontend) ───────────────────────────────────────────
CONSOLE_UI := internal/admin/ui
CONSOLE_DIST := internal/admin/assets/dist

console-dev:
	cd $(CONSOLE_UI) && pnpm dev

console-build: console-check
	cd $(CONSOLE_UI) && pnpm run build

console-check:
	cd $(CONSOLE_UI) && pnpm run typecheck
	cd $(CONSOLE_UI) && pnpm run lint
	cd $(CONSOLE_UI) && pnpm run test:coverage

# Build frontend assets then the full Go binary with console tag.
build-console: console-build
	go build -tags "console" -ldflags "$(JUL_LDFLAGS)" -o jul ./cmd/jul

# Build the full Go binary with all tags.
build-full:
	go build -tags "$(FULL_TAGS)" -ldflags "$(JUL_LDFLAGS)" -o jul ./cmd/jul

# Full opt-in feature tag set — keep in sync with .github/workflows/ci.yml
FULL_TAGS := brotli zstd acme console otel grpc http3 importer wasmplugins stream consul kubernetes waf

license-check:
	addlicense -check -c "Victor Niharra <vniharrafe@gmail.com>" -l agpl -s \
	  -ignore "**/node_modules/**" \
	  -ignore "**/.git/**" \
	  -ignore "**/assets/dist/**" \
	  -ignore "**/coverage/**" \
	  -ignore "**/pnpm-lock.yaml" \
	  -ignore "**/*.log" \
	  -ignore "**/*.exe" \
	  -ignore "**/go.mod" \
	  -ignore "**/go.sum" \
	  -ignore "**/tmp/**" \
	  -ignore "**/jul-data/**" \
	  -ignore "**/*-golden.*" \
	  cmd/ internal/ examples/
