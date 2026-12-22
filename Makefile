# Build, test and check the Trellis programs. Standard Go tooling only;
# the code generators are pinned as tools in go.mod.

PROGRAMS := trellis-api trellis-compiler trellis-reconciler trellis-template trellis-db trellis-provider-fake trellis-provider-aws trellis-provider-azure

.PHONY: gen gen-check build test e2e vet fmt-check lint run db db-reset templates up up-aws up-azure down

# Settings for make run, db and db-reset. Override like: make run ADDR=:9090
DB_URL ?= $(or $(TRELLIS_DB_URL),postgres://localhost:5432/trellis)
ADDR   ?= :8080
# A mapping file for org/placement-resolver@1, if a template needs it.
MAP    ?=
TEMPLATES := $(wildcard templates/*.yaml)

# Regenerate code from the API spec (oapi-codegen) and the SQL (sqlc).
# The result is committed; gen-check fails if it is stale.
gen:
	go tool oapi-codegen -config api/oapi-codegen.yaml api/openapi.yaml
	go tool sqlc generate

gen-check: gen
	@git diff --exit-code -- internal/api/api.gen.go internal/store \
		|| (echo "generated code is stale: run make gen and commit the result"; exit 1)
	@test -z "$$(git ls-files --others --exclude-standard -- internal/api internal/store | grep -E '\.gen\.go$$|^internal/store/')" \
		|| (echo "generated files are not committed"; exit 1)

build:
	go build -o bin/ $(addprefix ./cmd/,$(PROGRAMS))

# Unit and database tests. Database tests need TRELLIS_TEST_DB_URL and are
# skipped without it.
test:
	go test ./...

# The exit checks only: real programs against a fresh database.
e2e:
	@test -n "$$TRELLIS_TEST_DB_URL" || (echo "TRELLIS_TEST_DB_URL is not set"; exit 1)
	go test -count=1 ./test/e2e/

vet:
	go vet ./...
	go vet -tags testintents ./internal/compiler/intenttype/builtin

fmt-check:
	@files="$$(gofmt -l .)"; \
	if [ -n "$$files" ]; then echo "not gofmt-formatted:"; echo "$$files"; exit 1; fi

# vet, formatting, and the rules on imports: internal/core and
# internal/compiler/plan stay pure, provider/ stays apart from the engine, and
# the AWS services stay apart from each other.
lint: vet fmt-check
	go test -run 'TestRulesArePure|TestProvidersStandAlone|TestServicesStandApart' ./internal/core/ ./provider/ ./provider/aws/

# Start Trellis on your machine: the API (and its web page), the compiler and
# the reconciler, with their output side by side. Sets up the database the
# first time. Ctrl-C stops all three; if one stops, the others are stopped.
run: build db
	@echo "Trellis is starting: open http://localhost$(ADDR)/  (Ctrl-C stops it)"
	@export TRELLIS_DB_URL='$(DB_URL)' TRELLIS_API_ADDR='$(ADDR)' TRELLIS_PLACEMENT_MAP='$(MAP)'; \
	dir="$$(mktemp -d)"; pids=""; \
	for p in api compiler reconciler; do \
		mkfifo "$$dir/$$p"; \
		awk -v p="$$p" '{ printf "%-11s| %s\n", p, $$0; fflush() }' < "$$dir/$$p" & \
		bin/trellis-$$p > "$$dir/$$p" 2>&1 & \
		pids="$$pids $$!"; \
	done; \
	trap 'kill $$pids 2>/dev/null; wait; rm -rf "$$dir"; echo "Trellis stopped."' EXIT; \
	trap 'exit 0' INT TERM; \
	while :; do \
		for pid in $$pids; do kill -0 $$pid 2>/dev/null || { echo "A Trellis program stopped; stopping the rest."; exit 1; }; done; \
		sleep 1; \
	done

# Make the database ready: create it if it's missing, apply the schema if
# it isn't there, and publish the templates (publishing a version again is a
# no-op). Never deletes anything. Needs a running Postgres, not its tools.
db: build
	@TRELLIS_DB_URL='$(DB_URL)' bin/trellis-db setup
	@$(MAKE) --no-print-directory templates DB_URL='$(DB_URL)'

# Start from an empty database: drops every intent and resource Trellis
# holds in DB_URL (the schema trellis, and the fake cloud with it).
db-reset: build
	@TRELLIS_DB_URL='$(DB_URL)' bin/trellis-db reset
	@$(MAKE) --no-print-directory templates DB_URL='$(DB_URL)'

templates:
	@out="$$(TRELLIS_DB_URL='$(DB_URL)' bin/trellis-template load $(TEMPLATES) 2>&1)" || { echo "$$out"; exit 1; }; \
	echo "$$out" | grep -v -e ' ok (' -e ' unchanged (' || true; \
	echo "Database ready ($(words $(TEMPLATES)) template files loaded)"

# Everything in Docker, with a pretend cloud. Nothing else to install.
up:
	docker compose up --build -d --wait api reconciler provider compiler
	@echo "Trellis is running: open http://localhost:$${PORT:-8080}/  (make down stops it)"

# The same against real AWS, signed in as your AWS tools are (AWS_PROFILE).
COMPOSE_AWS := TRELLIS_UID=$$(id -u) docker compose -f compose.yaml -f compose.aws.yaml
up-aws:
	$(COMPOSE_AWS) up --build -d --wait api reconciler provider compiler
	@echo "Trellis is running against AWS: open http://localhost:$${PORT:-8080}/  (make down stops it; what it made in AWS stays)"

# The same against real Azure, signed in as a service principal (AZURE_CLIENT_ID).
COMPOSE_AZURE := docker compose -f compose.yaml -f compose.azure.yaml
up-azure:
	$(COMPOSE_AZURE) up --build -d --wait api reconciler provider compiler
	@echo "Trellis is running against Azure: open http://localhost:$${PORT:-8080}/  (make down stops it; what it made in Azure stays)"

# Stops any of them. Intents are kept; add -v to a docker compose down to drop them.
down:
	docker compose down
	@$(COMPOSE_AWS) down
	@$(COMPOSE_AZURE) down
