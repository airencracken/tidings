PORT ?= 8085
MUTATION_TABLES := scripts/mutations.json scripts/audit-mutations.json
.DEFAULT_GOAL := help

.PHONY: help demo build run test check check-base test-mutation-anchors test-mutations test-mutation-shard test-browser fuzz-smoke scale catalog-profiles
help:
	@printf 'Tidings\n\n  make demo [PORT=9000]  Disposable demo with sample stories and logins\n  make build             Build the standalone server\n  make run               Run your instance using TIDINGS_* settings\n  make check             Formatting, vet, race tests, and mutations\n  make test-browser      Browser checks\n  make fuzz-smoke        Feed and OPML parser fuzzing\n  make scale             Time reading pages on a 200,000-story household\n  make catalog-profiles  Refresh the directory'"'"'s story profiles (fetches every catalog feed)\n'
demo:
	go run -buildvcs=false ./scripts/demo -port "$(PORT)"
build:
	go build -trimpath -ldflags "-X main.version=$$(cat VERSION)" -o bin/tidings ./cmd/tidings
run:
	go run ./cmd/tidings serve
test:
	go test -race ./...
# check confirms every mutation entry still matches the code, then runs
# check-base and test-mutations CHECK_JOBS steps at a time with each step's
# output printed whole. CI runs check-base and the mutation shards in
# parallel jobs instead.
CHECK_JOBS ?= 4
check: test-mutation-anchors
	@$(MAKE) --no-print-directory -j$(CHECK_JOBS) --output-sync=target check-base test-mutations
check-base: test-suite-assets test-config test-cli
	python3 scripts/comfy.py test-containers
	python3 scripts/release/test_config.py
	python3 scripts/test_project.py
	python3 scripts/test_mutation_shard.py
	test -z "$$(gofmt -l cmd internal deploy scripts/demo)"
	go vet ./...
	$(MAKE) --no-print-directory test-race
# RACE_SHARD=I/N runs every Nth race test, starting at test I; CI spreads
# shards 0 to N-1 over parallel jobs.
RACE_SHARD ?= 0/1
.PHONY: test-race
test-race:
	GOWORK=off python3 scripts/comfy.py race --shard "$(RACE_SHARD)"
# Every mutation entry must still match the code exactly once and name one
# test; this takes about a second, so it runs before the slow checks.
test-mutation-anchors:
	python3 scripts/comfy.py mutate --check $(MUTATION_TABLES)
test-mutations:
	python3 scripts/comfy.py mutate $(MUTATION_TABLES)
# Shard MUTATION_SHARD=I/N of the entries test-mutations tests; shards 0 to
# N-1 together test every entry once. See scripts/mutation_shard.py.
test-mutation-shard:
	@dir=$$(mktemp -d) || exit 1; \
		table=$$(python3 scripts/mutation_shard.py "$(MUTATION_SHARD)" "$$dir" $(MUTATION_TABLES)); \
		status=$$?; \
		if [ "$$status" -eq 0 ]; then python3 scripts/comfy.py mutate "$$table"; status=$$?; fi; \
		rm -r -- "$$dir" || exit 1; \
		exit "$$status"
test-browser: build
	node scripts/browser/check.mjs
# The preview of Worth a look is built only with its own tag.
.PHONY: test-preview
test-preview:
	go test -tags preview -run 'Answers|Preview' ./internal/reader ./scripts/lookpreview
catalog-profiles:
	go run -buildvcs=false ./scripts/catalogprofile
scale:
	TIDINGS_SCALE=1 go test ./internal/reader -run '^TestScale' -count=1 -v -timeout 30m
fuzz-smoke:
	go test ./internal/reader -run '^$$' -fuzz '^FuzzParseFeed$$' -fuzztime 3s -parallel 2
	go test ./internal/meaning -run '^$$' -fuzz '^FuzzSense$$' -fuzztime 3s -parallel 2
	go test ./internal/reader -run '^$$' -fuzz '^FuzzSavedSearchTerms$$' -fuzztime 3s -parallel 2
	go test ./internal/reader -run '^$$' -fuzz '^FuzzMutedKeyword$$' -fuzztime 3s -parallel 2
	go test ./internal/reader -run '^$$' -fuzz '^FuzzSpelledOut$$' -fuzztime 3s -parallel 2
	go test ./internal/reader -run '^$$' -fuzz '^FuzzEachClue$$' -fuzztime 3s -parallel 2
	go test ./internal/reader -run '^$$' -fuzz '^FuzzOPML$$' -fuzztime 3s -parallel 2
	go test ./internal/reader -run '^$$' -fuzz '^FuzzSharedAddress$$' -fuzztime 3s -parallel 2
	go test ./internal/reader -run '^$$' -fuzz '^FuzzBlogrollPage$$' -fuzztime 3s -parallel 2
	go test ./internal/reader -run '^$$' -fuzz '^FuzzDecodeExport$$' -fuzztime 3s -parallel 2
	go test ./internal/reader -run '^$$' -fuzz '^FuzzArticleMarkup$$' -fuzztime 3s -parallel 2
	go test ./internal/reader -run '^$$' -fuzz '^FuzzCleanArticleURL$$' -fuzztime 3s -parallel 2
	go test ./internal/reader -run '^$$' -fuzz '^FuzzAdaptiveScheduleBounds$$' -fuzztime 3s -parallel 2
	go test ./internal/reader -run '^$$' -fuzz '^FuzzStoryPolicy$$' -fuzztime 3s -parallel 2
	go test ./internal/reader -run '^$$' -fuzz '^FuzzFeedDate$$' -fuzztime 3s -parallel 2
	go test ./internal/reader -run '^$$' -fuzz '^FuzzReadingBearerMatchesLegacy$$' -fuzztime 3s -parallel 2

PREFIX ?= /usr/local
DESTDIR ?=
install: build
	install -d "$(DESTDIR)$(PREFIX)/bin"
	install -m 0755 bin/tidings "$(DESTDIR)$(PREFIX)/bin/tidings"
install-systemd: install
	install -d "$(DESTDIR)/etc/tidings" "$(DESTDIR)/usr/local/lib/systemd/system"
	install -m 0644 deploy/systemd/tidings.service "$(DESTDIR)/usr/local/lib/systemd/system/tidings.service"
	@if [ -e "$(DESTDIR)/etc/tidings/tidings.env" ] || [ -L "$(DESTDIR)/etc/tidings/tidings.env" ]; then \
		echo "Keeping existing $(DESTDIR)/etc/tidings/tidings.env"; \
	else install -m 0600 deploy/systemd/tidings.env "$(DESTDIR)/etc/tidings/tidings.env"; fi
install-openrc: install
	install -d "$(DESTDIR)/etc/init.d" "$(DESTDIR)/etc/conf.d"
	install -m 0755 deploy/openrc/tidings "$(DESTDIR)/etc/init.d/tidings"
	@if [ -e "$(DESTDIR)/etc/conf.d/tidings" ] || [ -L "$(DESTDIR)/etc/conf.d/tidings" ]; then \
		echo "Keeping existing $(DESTDIR)/etc/conf.d/tidings"; \
	else install -m 0600 deploy/openrc/tidings.conf "$(DESTDIR)/etc/conf.d/tidings"; fi

# Service installation is explicit; these targets never start or enable it.

.PHONY: install install-systemd install-openrc

.PHONY: test-containers test-container-registry
test-containers:
	python3 scripts/comfy.py test-containers
test-container-registry:
	python3 scripts/comfy.py container-registry

.PHONY: test-cli
test-cli: build
	python3 "$$(go list -m -f '{{.Dir}}' github.com/airencracken/comfylib)/tools/check_password_cli.py" --binary bin/tidings --command create-owner --data-env TIDINGS_DATA_DIR --prompt "Password: " --confirmation "Confirm password: "
	python3 "$$(go list -m -f '{{.Dir}}' github.com/airencracken/comfylib)/tools/check_setup.py" --binary bin/tidings --app tidings

.PHONY: test-config
test-config:
	python3 scripts/comfy.py service-config

.PHONY: test-suite-assets
test-suite-assets: ## Verify shared module integration and deployment contracts
	python3 scripts/comfy.py check
	python3 scripts/comfy.py check-docs
	python3 scripts/comfy.py suite-deployment
	python3 scripts/comfy.py release-dispatch

.PHONY: release-preflight test-metrics-browser
release-preflight:
	python3 scripts/comfy.py release-plan --require-clean --cold-cache --output .release/plan.json

test-metrics-browser:
	python3 scripts/comfy.py metrics-browser
