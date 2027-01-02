.PHONY: build test fmt fmt-check vet lint check ci smoke contract-check check-skills check-docs-cli check-docs-links docs-cli hook-env-check mod-tidy-check check-board-page check-public-source handoff-check check-handoff check-owner-notify

GO_FILES := $(shell find . -name '*.go' -not -path './vendor/*' -not -path './.worktrees/*' -not -path './.agent-mail/*' -not -path './.git/*')
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
# GoReleaser {{.Version}} is bare semver; strip one leading v from VERSION.
EMBED_VERSION := $(patsubst v%,%,$(VERSION))
GOLANGCI_LINT_CACHE ?= $(CURDIR)/.golangci-cache
# Keep this in lockstep with the version pinned in .github/workflows/ci.yml.
GOLANGCI_LINT_VERSION := 2.13.1
# Use go.mod's toolchain so gofmt and golangci-lint do not drift from
# setup-go: a newer local Go writes export data the linter cannot read.
# Without a toolchain line, the go line names the release (go 1.27 is go1.27.0).
GO_LINE := $(shell sed -n 's/^go //p' go.mod)
GO_TOOLCHAIN := $(or $(shell sed -n 's/^toolchain //p' go.mod),go$(GO_LINE)$(if $(word 3,$(subst ., ,$(GO_LINE))),,.0))
GOFMT := $(shell GOTOOLCHAIN=$(GO_TOOLCHAIN) go env GOROOT)/bin/gofmt
# amq-link is a module of its own, so its libraries stay out of AMQ's. A ./...
# pattern of the root module does not reach it.
LINK_GO := GOWORK=off go -C cmd/amq-link

build:
	go build -ldflags "-X main.version=$(EMBED_VERSION)" -o amq ./cmd/amq
	go build -ldflags "-X main.version=$(EMBED_VERSION)" -o amq-keepalive ./cmd/amq-keepalive
	go build -ldflags "-X main.version=$(EMBED_VERSION)" -o amq-bridge ./cmd/amq-bridge
	go build -ldflags "-X main.version=$(EMBED_VERSION)" -o amq-acp ./cmd/amq-acp
	go build -ldflags "-X main.version=$(EMBED_VERSION)" -o amq-remote ./cmd/amq-remote
	go build -ldflags "-X main.version=$(EMBED_VERSION)" -o amq-owner-sign ./cmd/amq-owner-sign
	go build -ldflags "-X main.version=$(EMBED_VERSION)" -o amq-board ./cmd/amq-board
	go build -ldflags "-X main.version=$(EMBED_VERSION)" -o amq-chatwatch ./cmd/amq-chatwatch
	go build -ldflags "-X main.version=$(EMBED_VERSION)" -o amq-push ./cmd/amq-push
	go build -ldflags "-X main.version=$(EMBED_VERSION)" -o amq-zap ./cmd/amq-zap
	go build -ldflags "-X main.version=$(EMBED_VERSION)" -o amq-door ./cmd/amq-door
	$(LINK_GO) build -ldflags "-X main.version=$(EMBED_VERSION)" -o "$(CURDIR)/amq-link" .

# Every target that runs go test goes through this rule: the Go environment is
# resolved from the real home first, then HOME points at a scratch directory.
# Harness-specific configuration paths take precedence over HOME, so remove
# them to keep tests away from the developer's harness settings. The scratch
# directory is a short private child of the real home: unix-socket paths below
# it have a length limit, and the --inject-via ancestor check refuses a home
# below a shared directory such as /tmp.
define with_scratch_home
@set -eu; \
	export GOCACHE="$$(go env GOCACHE)" GOMODCACHE="$$(go env GOMODCACHE)" GOPATH="$$(go env GOPATH)" GOENV="$$(go env GOENV)"; \
	. scripts/test-scratch-home.sh; \
	scratch="$$(mktemp -d "$$HOME/.amq-th.XXXXXX")"; \
	unset CLAUDE_CONFIG_DIR CODEX_HOME; \
	HOME="$$scratch" USERPROFILE="$$scratch" $(1)
endef

test:
	$(call with_scratch_home,go test ./...)
	$(call with_scratch_home,$(LINK_GO) test ./...)

fmt:
	$(GOFMT) -w $(GO_FILES)

fmt-check:
	@out="$$($(GOFMT) -l $(GO_FILES))" || exit 1; \
		if [ -n "$$out" ]; then echo "gofmt needed:" >&2; echo "$$out" >&2; exit 1; fi

vet:
	go vet ./...
	$(LINK_GO) vet ./...

lint:
	@command -v golangci-lint >/dev/null 2>&1 || { echo "golangci-lint not installed. Install from https://golangci-lint.run/usage/install/"; exit 1; }
	@actual="$$(golangci-lint version --short 2>/dev/null || true)"; \
	if [ "$$actual" != "$(GOLANGCI_LINT_VERSION)" ]; then \
		echo "golangci-lint $(GOLANGCI_LINT_VERSION) required (found $${actual:-unknown}); install that version from https://golangci-lint.run/usage/install/"; \
		exit 1; \
	fi
	GOTOOLCHAIN=$(GO_TOOLCHAIN) GOLANGCI_LINT_CACHE="$(GOLANGCI_LINT_CACHE)" golangci-lint run --allow-serial-runners
	cd cmd/amq-link && GOWORK=off GOTOOLCHAIN=$(GO_TOOLCHAIN) GOLANGCI_LINT_CACHE="$(GOLANGCI_LINT_CACHE)" golangci-lint run --allow-serial-runners

# Keep this hostile AMQ context tuple aligned with smoke-test.sh's startup scrub.
smoke:
	AM_ROOT=/smoke/inherited/root \
	AM_ROOT_ID=smoke-inherited-root-id \
	AM_ME=smoke-caller \
	AM_BASE_ROOT=/smoke/inherited/base \
	AM_BASE_ROOT_ID=smoke-inherited-base-root-id \
	AM_SESSION=smoke-session \
	AMQ_GLOBAL_ROOT=/smoke/inherited/global \
	AMQ_WAKE_OWNER=smoke-inherited-wake-owner \
	./scripts/smoke-test.sh

# All static gates. The pre-push hook runs check-public-source and fmt-check,
# and CI runs the rest on each pull request.
check: check-public-source check-skills check-docs-cli check-docs-links check-board-page check-handoff check-owner-notify mod-tidy-check fmt-check vet lint

ci: check test smoke contract-check hook-env-check

# Verify changed Go packages on every supported desktop OS, run the static
# gates, and prove the exact local head is already pushed.
handoff-check:
	@bash scripts/handoff-check.sh

check-public-source:
	@python3 scripts/check_public_source.py

check-handoff:
	@python3 scripts/test_handoff_check.py

check-owner-notify:
	@python3 -m unittest scripts/test_owner_notify.py

mod-tidy-check:
	@go mod tidy -diff
	@$(LINK_GO) mod tidy -diff

hook-env-check:
	@sh scripts/test_pre_push_hook_env.sh
	@sh scripts/test_install_hooks.sh

contract-check:
	@sh scripts/probe-codex-app-execute-javascript_test.sh
	@bash scripts/check-keepalive-amq-contract_test.sh
	@candidate_dir="$$(mktemp -d "$${TMPDIR:-/tmp}/amq-keepalive-candidate.XXXXXX")"; \
		trap 'rm -rf "$$candidate_dir"' EXIT; \
		go build -o "$$candidate_dir/amq" ./cmd/amq; \
		bash scripts/check-keepalive-amq-contract.sh "$$candidate_dir/amq"

# Skill integrity: plugins/amq-cli/skills/ is canonical; skills, .claude, .agents, and .grok skills are symlinks.
# Negative fixtures run first so fail-open checkers cannot hide behind a later live pass.
check-skills:
	@bash scripts/test_check_skills.sh
	@python3 scripts/test_check_skill_commands.py
	@python3 scripts/test_check_public_source.py
	@scratch="$$(mktemp -d "$${TMPDIR:-/tmp}/amq-public-source.XXXXXX")"; \
		trap 'rm -rf "$$scratch"' EXIT; \
		AMQ_SCRATCH="$$scratch" LOGNAME=example HOME="$$scratch" python3 scripts/test_check_public_source_git.py
	@bash scripts/check-skills.sh
	@python3 scripts/check-plugins.py
	@set -eu; \
		tmp_dir="$$(mktemp -d "$${TMPDIR:-/tmp}/amq-skill-commands.XXXXXX")"; \
		trap 'rm -rf "$$tmp_dir"' EXIT; \
		go build -o "$$tmp_dir/amq" ./cmd/amq; \
		go build -o "$$tmp_dir/amq-board" ./cmd/amq-board; \
		python3 scripts/check-skill-commands.py --root . --amq "$$tmp_dir/amq" --amq-board "$$tmp_dir/amq-board"

# Board scripts build no markup or event handler from a string. View
# partials carry no inline code: escaping stays in html/template.
check-board-page:
	@! grep -RniE --include='*.js' 'innerHTML|outerHTML|insertAdjacentHTML|document\.write|setAttribute\(.on[a-z]|\.on[a-z]+[[:space:]]*=[^=]' internal/board/web || \
		{ echo "board page script uses a DOM API that parses strings as markup or code" >&2; exit 1; }

	@! grep -RniE '<[[:space:]]*(script|style)([[:space:]>]|$$)|javascript[[:space:]]*:|(^|[[:space:]])on[a-z]+[[:space:]]*=' internal/board/web/views || \
		{ echo "board view templates contain inline script, style, or event handlers" >&2; exit 1; }

# Generate the human-facing command reference from the real CLI help output.
docs-cli:
	@set -eu; \
		tmp_dir="$$(mktemp -d "$${TMPDIR:-/tmp}/amq-cli-docs.XXXXXX")"; \
		trap 'rm -rf "$$tmp_dir"' EXIT; \
		go build -o "$$tmp_dir/amq" ./cmd/amq; \
		python3 scripts/generate-cli-docs.py --binary "$$tmp_dir/amq" --output docs/cli.md

# Check relative links and heading anchors in tracked Markdown files.
check-docs-links:
	@go run ./scripts/check-docs-links

# Check generated CLI docs without modifying the worktree.
check-docs-cli:
	@set -eu; \
		tmp_dir="$$(mktemp -d "$${TMPDIR:-/tmp}/amq-cli-docs.XXXXXX")"; \
		trap 'rm -rf "$$tmp_dir"' EXIT; \
		go build -o "$$tmp_dir/amq" ./cmd/amq; \
		python3 scripts/generate-cli-docs.py --binary "$$tmp_dir/amq" --output "$$tmp_dir/cli.md"; \
		cmp -s docs/cli.md "$$tmp_dir/cli.md" || { echo "docs/cli.md is stale; run make docs-cli" >&2; exit 1; }
