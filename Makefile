# db-lt — the seven-target contract from BENCHMARK-STANDARD §3.
#
#   make up       provision or start dependencies
#   make verify   correctness gates; nothing timed runs until these pass
#   make bench    the clean timing pass  -> results/<run-id>/
#   make profile  the instrumented pass  -> profiles/<run-id>/
#   make report   results/ -> reports/ + charts/. Offline. No network, no database.
#   make down     tear everything down, volumes and cloud resources included
#   make all      up -> verify -> bench -> profile -> report -> down
#
# Every recipe below is a single command, and anything with a loop or a
# conditional lives in scripts/. That is not a style preference: stock macOS ships
# GNU Make 3.81, which predates .ONESHELL, so a multi-line recipe runs each line
# in its own shell and a `for` loop dies with "unexpected end of file". Requiring
# gmake would be a reproduction barrier for the first reader on a Mac. The scripts
# are also independently runnable and shellcheck-able, which the recipes were not.

SHELL := /bin/bash
MAKEFLAGS += --no-builtin-rules

include infra/params/images.env
export

# ---------------------------------------------------------------------------
# Knobs. BENCHMARK-STANDARD §3 requires these be environment overrides so the
# matrix is a shell loop rather than a new binary.
#
# No trailing `# comment` on any assignment below: Make keeps the whitespace
# before the hash, so `TIER ?= L    # loopback` sets TIER to "L    " and every
# later comparison against "C" silently never matches.
# ---------------------------------------------------------------------------

# L = PostgreSQL on loopback (driver CPU visible). C = RDS in the same AZ.
TIER        ?= L
# §7: ten repetitions minimum, each one a fresh process.
REPS        ?= 10
# Offered operations per second, open loop.
RATE        ?= 3000
# 1 = the publishable dataset. 0.02 = CI. 0.05 = laptop.
SCALE       ?= 1
VARIANT     ?= all
SUITE       ?= all
GOMEMLIMIT  ?=
GOGC        ?=
RUN_ID      ?=

PGHOST      ?= localhost
PGPORT      ?= 55432
PGUSER      ?= dblt
PGPASSWORD  ?= dblt
PGDATABASE  ?= dblt
CONTAINER   ?= dblt-pg

DSN := postgres://$(PGUSER):$(PGPASSWORD)@$(PGHOST):$(PGPORT)/$(PGDATABASE)?sslmode=disable

export CONTAINER PGHOST PGPORT PGUSER PGPASSWORD PGDATABASE

.PHONY: all up down verify bench profile report hooks generate migrate migrate-down \
        psql fmt lint test test-integration tidy-check gen-check clean help

.DEFAULT_GOAL := help

help:
	@echo "db-lt — the contract in BENCHMARK-STANDARD §3."
	@echo
	@grep -hE '^[a-z][a-z-]*:.*?## .*$$' $(firstword $(MAKEFILE_LIST)) \
	  | sort | awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-18s\033[0m %s\n", $$1, $$2}'
	@echo
	@echo "Knobs: TIER=$(TIER) REPS=$(REPS) RATE=$(RATE) SCALE=$(SCALE) VARIANT=$(VARIANT) SUITE=$(SUITE)"

# ---------------------------------------------------------------------------
# Dependencies
# ---------------------------------------------------------------------------

up: ## Start dependencies (TIER=L: pinned Postgres in Docker; TIER=C: terraform apply)
ifeq ($(TIER),C)
	@scripts/refuse.sh "up TIER=C" "infra/ lands in a later phase."
else
	@scripts/pg-up.sh
endif

down: ## Tear everything down, volumes included
ifeq ($(TIER),C)
	@scripts/refuse.sh "down TIER=C" "infra/ lands in a later phase."
else
	@docker rm -f -v $(CONTAINER) >/dev/null 2>&1 || true
	@echo "torn down"
endif

migrate: ## Apply every migration in order
	@scripts/migrate.sh up

migrate-down: ## Unwind every migration in reverse order
	@scripts/migrate.sh down

psql: ## Interactive shell against the running database
	@docker exec -it $(CONTAINER) psql -U $(PGUSER) -d $(PGDATABASE)

# ---------------------------------------------------------------------------
# Code generation and hygiene
# ---------------------------------------------------------------------------

hooks: ## Install the identity/hygiene pre-commit hook
	@git config core.hooksPath .githooks && echo "core.hooksPath = .githooks"

generate: ## Regenerate everything derived from enums.yaml
	@go generate ./...

gen-check: ## Fail if any generated file is stale
	@go run ./cmd/schemagen -in internal/domain/enums.yaml -root . -check

tidy-check: ## Fail if go.mod/go.sum are not tidy
	@go mod tidy && git diff --exit-code -- go.mod go.sum

fmt: ## Format
	@gofmt -w $$(git ls-files '*.go')

lint: ## Build, vet, formatting, and generated-file freshness
	@scripts/lint.sh

test: ## Unit tests with the race detector
	@go test -race -count=1 ./...

test-integration: ## Tests that need a live database
	@DBLT_TEST_DSN='$(DSN)' go test -tags integration -race -count=1 ./...

# ---------------------------------------------------------------------------
# The measurement contract
# ---------------------------------------------------------------------------

verify: ## Correctness gates. Nothing timed runs until these pass.
	@$(MAKE) --no-print-directory lint
	@$(MAKE) --no-print-directory test
	@$(MAKE) --no-print-directory test-integration
	@echo
	@echo "verify: green — schema, enums, codegen freshness, and the live-database"
	@echo "        drift gates. The golden-fixture gate (all variants byte-identical"
	@echo "        on one fixture) arrives with the variants; until then bench refuses."

bench: ## The clean timing pass -> results/<run-id>/
	@scripts/refuse.sh bench \
	  "BENCHMARK-STANDARD §7: bench must not run unless verify can pass, and the" \
	  "golden-fixture gate does not exist yet. A number produced now would have" \
	  "nothing asserting the variants agree — which is the only thing that makes" \
	  "comparing them meaningful."

profile: ## The instrumented pass -> profiles/<run-id>/
	@scripts/refuse.sh profile "the harness lands in a later phase."

report: ## results/ -> reports/ + charts/. Offline: no network, no database.
	@scripts/refuse.sh report "the report generator lands in a later phase."

all: ## up -> verify -> bench -> profile -> report -> down
	@$(MAKE) --no-print-directory up
	@$(MAKE) --no-print-directory migrate
	@$(MAKE) --no-print-directory verify
	@$(MAKE) --no-print-directory bench
	@$(MAKE) --no-print-directory profile
	@$(MAKE) --no-print-directory report
	@$(MAKE) --no-print-directory down

clean: ## Remove build output. Never touches results/ or profiles/ — those are the asset.
	@rm -rf bin/
	@echo "cleaned build output; results/ and profiles/ untouched"
