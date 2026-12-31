# Plugin Directory Submission Packs

Prepared submission metadata, validation commands, and post-release update
steps for the `amq-cli` skills-only plugin (`plugins/amq-cli/`). Submissions
and terms acceptance are performed manually by the owner.

## Shared metadata

- **Plugin ID (`name`):** `amq-cli` (never rename; existing installs key on it)
- **Display name:** `Agent Message Queue`
- **Short description (<= 30 chars):** `Run coding-agent teams locally`
- **Description:** `Agent Message Queue — run a team of coding agents on your own computers through local mailboxes, seat launch and wake, work items, a fleet board, remote control, and multi-host links.`
- **Author:** `Aviv Sinai` (`https://github.com/avivsinai`)
- **Homepage / Repository:** `https://github.com/avivsinai/agent-message-queue`
- **Privacy policy:** `https://github.com/avivsinai/agent-message-queue/blob/main/docs/privacy.md`
- **Support:** `https://github.com/avivsinai/agent-message-queue/issues`
- **License:** `MIT` (`plugins/amq-cli/LICENSE`)
- **Icon:** `plugins/amq-cli/assets/icon.png` (square PNG, under 5 MiB)

### Three example prompts

1. `Check my AMQ inbox, drain actionable mail, and reply on the existing thread.`
2. `Act as the fleet reviewer for PR #123 at commit <sha> and return a GO or NO-GO verdict over AMQ.`
3. `Pair this laptop's AMQ queue with my Linux build host using amq-bridge and amq-link.`

---

## 1. Anthropic (Claude Plugin Directory)

- **Portal:** `https://claude.ai/directory/manage` -> **Submit new** -> **Plugin bundle**
- **Source:**
  - Repository: `https://github.com/avivsinai/agent-message-queue`
  - Plugin path: `plugins/amq-cli`
  - Ref: `main` (or release tag `vX.Y.Z`)
- **Local validator:**
  ```bash
  claude plugin validate plugins/amq-cli --profile directory --strict
  ```
- **Data-handling disclosures:** No personal data stored remotely; no telemetry;
  skills run locally installed `amq` / `amq-board` commands; optional network
  companions connect only to user-configured endpoints. Not for under-18s.
- **Updates after release:** Push to `main` (or tracked tag) with the bumped
  `version` in `plugins/amq-cli/.claude-plugin/plugin.json` (updated by Release
  Please). The portal re-checks automatically or via **Check for new commits**.

---

## 2. OpenAI (ChatGPT / Codex Plugin Directory)

- **Portal:** `https://platform.openai.com/plugins` -> **Create plugin** ->
  **Skills only** -> upload ZIP.
- **Build the ZIP locally:**
  ```bash
  ./scripts/build-codex-plugin-zip.sh dist/amq-cli-plugin.zip
  ```
  The archive contains `amq-cli/.claude-plugin/plugin.json`, `README.md`,
  `LICENSE`, `assets/icon.png`, and `skills/<name>/SKILL.md` (with no hooks,
  MCP servers, `CLAUDE.md`, or `userConfig`).
- **Listing fields:**
  - Display name: `Agent Message Queue`
  - Short description: `Run coding-agent teams locally`
  - Category: `Developer Tools`
  - Website: `https://github.com/avivsinai/agent-message-queue`
  - Support URL: `https://github.com/avivsinai/agent-message-queue/issues`
  - Privacy Policy URL: `https://github.com/avivsinai/agent-message-queue/blob/main/docs/privacy.md`
  - Icon (`composerIcon` & `logo`): `plugins/amq-cli/assets/icon.png`
- **Reviewer note:** The skills invoke the separately installed `amq` CLI
  (`brew install avivsinai/tap/amq`) on the user's machine; no credentials are
  collected or bundled.
- **Updates after release:** Rebuild `dist/amq-cli-plugin.zip` from the new
  release tag and upload it to the existing plugin entry with release notes.

---

## 3. xAI Grok (`xai-org/plugin-marketplace`)

- **Door:** Fork `xai-org/plugin-marketplace`, branch from `main`, add one
  entry to `.grok-plugin/marketplace.json`, regenerate the index, and open a PR.
- **Catalog entry template** (replace `<40-char-sha>` with the full lowercase
  commit SHA and `<X.Y.Z>` with the version of the same published release tag):
  ```json
  {
    "name": "amq-cli",
    "source": {
      "source": "url",
      "url": "https://github.com/avivsinai/agent-message-queue.git",
      "sha": "<40-char-sha>"
    },
    "description": "Agent Message Queue — run a team of coding agents on your own computers through local mailboxes, seat launch and wake, work items, a fleet board, remote control, and multi-host links.",
    "category": "development",
    "homepage": "https://github.com/avivsinai/agent-message-queue",
    "keywords": ["amq", "agents", "messaging", "maildir", "fleet", "coordination", "multi-host"],
    "version": "<X.Y.Z>",
    "author": "Aviv Sinai"
  }
  ```
- **Validators (run in the forked `xai-org/plugin-marketplace` checkout):**
  ```bash
  python3 scripts/generate-plugin-index.py
  python3 scripts/validate-catalog.py
  python3 scripts/generate-plugin-index.py --check
  ```
- **Updates after release:** Update `sha` and `version` in the existing
  `amq-cli` entry, re-run `generate-plugin-index.py` and `validate-catalog.py`,
  and open a PR.

---

## 4. Zero-downtime migration for `avivsinai/skills-marketplace`

`avivsinai/skills-marketplace` currently pins repo root (`source: "url"`) for
both `amq-cli` and `amq-spec` (both install the root manifest, which ships all
skills including `amq-spec`), while `amq-board` already uses `git-subdir`
(`path: "plugins/amq-board"`).

Migration order without a broken install window:
1. **This repo (merged first):** Move real skill files to `plugins/amq-cli/`,
   keep repo-root `skills -> plugins/amq-cli/skills` symlink and transitional
   root `.claude-plugin/plugin.json` pointing to `./skills/`.
2. **`avivsinai/skills-marketplace`:** Switch `amq-cli` from `url` to
   `git-subdir` (`path: "plugins/amq-cli"`) with the new description (removing
   "Symphony, Kanban"), and retire the duplicate `amq-spec` entry (since
   `amq-cli` already includes `amq-spec`).
3. **Follow-up in this repo (optional):** Once `avivsinai/skills-marketplace`
   tracks `plugins/amq-cli`, remove the transitional root
   `.claude-plugin/plugin.json` if no external consumer still pins repo root.
