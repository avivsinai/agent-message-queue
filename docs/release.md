# Release Process

Guide for the release owner. Follow these gates in order; ordinary
contributors do not create release branches, tags, or GitHub releases.

This document is the one home for cutting, verifying, signing, and recovering
AMQ releases. For ordinary contributions, see [CONTRIBUTING.md](../CONTRIBUTING.md).

## Requesting a release

Do not change release or skill version fields in an ordinary PR, and do not
create release branches, tags, or GitHub releases manually.

1. Run `scripts/release.sh X.Y.Z` from a checkout of `main`. The script
   dispatches Release Please on `main`, waits up to ten minutes, and prints the
   release PR URL.
2. Release Please alone updates `CHANGELOG.md`, `.release-please-manifest.json`,
   and skill/plugin metadata from conventional squash commits. Push and
   publication events only reconcile release labels.
3. The current release must be published before a newer version can be
   requested.
4. Wait for green required checks on the release PR. As release owner, run
   `./scripts/check-release-pr.sh <pr> X.Y.Z` directly before merging. It
   checks the [CI results](#release-checks), the release-only file list
   from `release-please-config.json`, `CHANGELOG.md` and
   `.release-please-manifest.json`, and the version on the pinned PR head.
   Merge only the printed head with `gh pr merge --match-head-commit`.
   Check again if the head changes. If `main` moves, refresh the PR with
   `scripts/release.sh X.Y.Z` and check again. An extra file takes the
   ordinary exact-head review path.
   Release timing is an owner decision. After publication, verify
   `brew update && brew upgrade amq` reports the release and that
   `amq --version` prints that version; report the result. A Homebrew
   publication failure is a release failure.
5. After publication and local upgrade, run `./scripts/verify-release.sh X.Y.Z`
   for a read-only check of the GitHub tag, published release assets, Homebrew
   stable version, installed `amq`, `amq-board`, `amq-zap` and `amq-link` versions,
   and any live `amq-board` watcher's running binary path and version.

A push to `main` updates this repository's entry in the AvivSinai marketplace.

## Release checks

Every PR and release commit runs Linux, Windows and macOS CI. An ordinary
push to `main` runs Linux and Windows. Its `macos-test` summary says that
macOS did not run. Two changes that passed separately can break macOS
together. The release PR tests them together before publication.

The release check requires green push CI on current `main` and a successful
PR run for the exact release head with all three macOS jobs successful.
The release head must have current `main` as its only parent.

## Commit titles and release notes

- PR titles use `type(scope): description`. Squash merge makes the PR title the
  conventional commit on `main`.
- Use `BEGIN_COMMIT_OVERRIDE` in the PR body, or edit the release PR, when
  release notes need multiple entries. Each entry is one conventional header of
  at most 72 characters, separated by a blank line.
- `make build` and GoReleaser embed the same bare semver (for example `0.63.0`,
  not `v0.63.0`); the Makefile strips one leading `v` from `VERSION`.

## Tagging, publication, and secrets

After the release PR merges:

1. `release-tag.yml` compares the release commit's tree with the merged PR
   head's tree. If another merge changed the tree, it waits up to 55 minutes
   for successful CI on the release commit, including all three macOS jobs.
   Missing or unsuccessful results block the tag. After CI passes, rerun the
   failed Release Tag job. The workflow also verifies version metadata,
   tests, smoke checks and embedded versions.
2. A repository-scoped GitHub App creates the immutable tag. PR and tag
   creation fail closed without an App token (there is no legacy token
   fallback). Tags are immutable: a retry accepts only the same commit.
3. `release.yml` publishes GitHub, Homebrew, and Scoop artifacts from that tag.

Required repository configuration:

- `RELEASE_APP_CLIENT_ID` (repository variable) and `RELEASE_APP_PRIVATE_KEY`
  (repository secret): GitHub App with repository contents and pull-request
  write permissions.
- The publisher uses the default workflow token for the GitHub release and,
  when `RELEASE_APP_CLIENT_ID` is set, mints an App token for the Homebrew tap
  and Scoop repositories, falling back to `HOMEBREW_TAP_GITHUB_TOKEN`.
- `SKILD_AUTH_JSON`: required by the `skill-publish` job.
- Tag protection: keep App-only tag protection disabled until an App-created
  release has been verified; then permit App tag creation and prohibit updates
  and deletion.

## Recovery dispatch

If **Resolve merged release pull request** fails before tagging, re-run the failed jobs in the same **Release Tag** run after GitHub links the merged PR to the commit.

For failed artifact publication, dispatch **Release** (`release.yml`) with
the existing tag instead of creating or moving a tag. Leave
`skip-skill-publish` enabled unless this run must also publish skills. Use
`goreleaser-config-from-workflow-ref` only when recovering a tag whose
packaging configuration failed; it builds the tag source with the dispatched
ref's packaging configuration.

For skill-only recovery after the immutable GitHub release exists, do not
repeat artifact publication through `release.yml`. Dispatch **Publish Skills**
(`publish-skill.yml`) with the existing tag and no alias transfer:

```bash
gh workflow run publish-skill.yml --ref main -f tag=vX.Y.Z -f alias-from-skill=''
```

`--ref main` selects the current workflow; `tag` selects the immutable skill
contents. In the Actions UI, select **main** under **Use workflow from**, then
enter `vX.Y.Z` only in **tag**. Do not select the release tag as the workflow
ref: it contains historical publisher tooling. The current workflow refuses
that selection before checkout or publication. A workflow stored on an older
tag has no such guard; select `main` to use this protection.

The dedicated workflow checks out the tag and default-branch publisher tooling.
Follow its run to canonical registry verification. It does not build or upload
release artifacts again.

## macOS codesigning and notarization

`scripts/codesign-macos.sh` signs every macOS binary with a Developer ID,
hardened runtime, and the Apple Events entitlement, then notarizes it, when all
six repository secrets are set:

- `APPLE_TEAM_ID`
- `APPLE_DEVELOPER_ID_P12_BASE64` (base64 of a `.p12` containing the "Developer
  ID Application" certificate, its key, and the Developer ID intermediate)
- `APPLE_DEVELOPER_ID_P12_PASSWORD`
- `APPLE_NOTARY_ISSUER_ID`
- `APPLE_NOTARY_KEY_ID`
- `APPLE_NOTARY_KEY_P8_BASE64` (base64 of an App Store Connect API `.p8`)

Set all six or none: with none, the release warns and signs ad-hoc; with a
partial set, it fails. macOS keys privacy grants such as Automation to the code
identity, which for ad-hoc code changes on every build so users must grant
again after each upgrade; Developer ID grants survive upgrades.

- Keep the `io.github.avivsinai.<binary>` bundle identifiers unchanged: a
  changed identifier or team makes every user grant again.
- The Homebrew formula only installs the binaries; never add a re-sign step
  there, because it replaces the Developer ID signature.

## Homebrew release verification

`verify-brew-release.yml` runs when `release.yml` publishes a release (and on
demand) to confirm the release installs from the real `avivsinai/tap/amq`
formula. It ignores non-release merges (where `release.yml` completes with its
`release` job skipped) and drafts or prereleases. It retries tap refresh and
install up to 6 times to absorb tap propagation lag, verifies `amq --version`
matches the released tag, and runs an `init`/`send`/`drain` round trip against
a throwaway queue root. It never writes to the tap.
