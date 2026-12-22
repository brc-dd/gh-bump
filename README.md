# gh-bump

A GitHub CLI extension and GitHub Action for automated versioning, changelogs, release pull requests, and GitHub Releases — for any language or package manager.

`gh bump` keeps things stateless and ecosystem-agnostic:

- **Zero config by default** — works out of the box for single-package repos; scales to monorepos via an optional `.github/bump.yml`.
- **The changelog is the manifest** — no separate state files or labels to track releases. Any version in `CHANGELOG.md` without a git tag is ready to release.
- **Format-preserving version updates** — splices only the version bytes in manifests so comments, formatting, and key order stay intact.
- **Publish with your own commands** — runs `post_tag` hooks in a clean checkout of the tagged commit with `GH_BUMP_*` environment variables.

## How it works

1. **Push commits** to your release branch using [Conventional Commits](https://www.conventionalcommits.org/).
2. **`gh bump pr`** opens (or updates) a single release pull request with bumped version files, updated `CHANGELOG.md`, and any `post_bump` hook outputs (such as lockfile updates). The commit is created via the GitHub API on top of your base branch tip, so it never has merge conflicts.
3. **Merge the PR** when you're ready to ship.
4. **`gh bump release`** sees the new untagged version in `CHANGELOG.md`, creates an annotated git tag, creates a draft GitHub Release, runs `post_tag` hooks in a clean worktree of that tag, and publishes the release.

## Install

```sh
gh extension install brc-dd/gh-bump
```

## Quickstart

Run `gh bump init` in your repository to scaffold `.github/bump.yml` and `.github/workflows/bump.yml`:

```sh
gh bump init
```

Or add the workflow directly to `.github/workflows/bump.yml`:

```yaml
name: bump

on:
  push:
    branches: [main]
  pull_request:
    types: [labeled, unlabeled]

permissions:
  contents: write
  pull-requests: write

concurrency:
  group: gh-bump-${{ github.event.pull_request.base.ref || github.ref_name }}
  cancel-in-progress: false

jobs:
  bump:
    if: >-
      github.event_name != 'pull_request' ||
      (startsWith(github.head_ref, 'gh-bump/release/') &&
        github.event.pull_request.head.repo.full_name == github.repository)
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v7
        with:
          fetch-depth: 0
          persist-credentials: false
          ref: ${{ github.event.pull_request.base.ref || github.ref }}
      - uses: brc-dd/gh-bump@v0.2.0
        with:
          command: ${{ github.event_name == 'pull_request' && 'pr' || 'auto' }}
```

> **Note on `GITHUB_TOKEN`:**
> - Workflows on release PRs opened with the default `GITHUB_TOKEN` either do not start or wait for manual approval (`action_required`). Pass a GitHub App token or PAT via `token:` if you want CI checks to run automatically on release PRs.
> - Tags created with `GITHUB_TOKEN` do not trigger `on: push: tags` workflows. Run publishing inside `post_tag` hooks, chain a downstream job using the action's `released` and `tag` outputs, or pass a GitHub App token / PAT.

## Commands

All commands accept `--config <file>` (default `.github/bump.yml` or `.github/bump.yaml`), repeatable `--package <name|path>`, and `--format json`. Run `gh bump <command> --help` for full details.

| Command | What it does |
| --- | --- |
| `gh bump version` | Print the next inferred version (`--current`, `--write`, `--bump`, `--prerelease`, `--format json`). |
| `gh bump changelog` | Generate markdown release notes (`--write`, `--tag`, `--from`, `--all`, `--offline`, `--format json`). |
| `gh bump pr` | Open, update, or close the release pull request (`--base`, `--bump`, `--prerelease`, `--dry-run`, `--format json`). |
| `gh bump release` | Tag, wait for CI if configured, run `post_tag` hooks, and publish ready releases (`--base`, `--wait`, `--skip-wait`, `--skip-hooks`, `--dry-run`, `--format json`). |
| `gh bump init` | Scaffold `.github/bump.yml` (with monorepo auto-detection) and `.github/workflows/bump.yml`. |

### Local examples

```sh
# See what the next version would be
gh bump version

# Force an explicit version or pre-release increment
gh bump version --bump 1.6.0
gh bump version --bump preminor --prerelease rc

# Preview release notes without calling GitHub
gh bump changelog --offline

# Preview the release PR without touching GitHub
gh bump pr --dry-run

# Cut a release candidate PR
gh bump pr --prerelease rc

# Release whatever is ready in CHANGELOG.md
gh bump release
```

## Versioning & overrides

Versions follow strict SemVer 2.0.0 (`MAJOR.MINOR.PATCH`), ignoring floating tags like `v1`.

- **From commits:** `BREAKING CHANGE:` / `!` → major (minor while `0.x` by default), `feat` → minor, other listed types (`fix`, `perf`, `revert`) → patch. Reverted commits cancel out with their reverts.
- **CLI `--bump`:** Accepts `patch`, `minor`, `major`, `prepatch`, `preminor`, `premajor`, `prerelease`, or an explicit semantic version (e.g. `1.6.0` or `0.27.0-0`). On `gh bump pr`, explicit `--bump` and `--prerelease` overrides are preserved in the PR across subsequent pushes until the PR is merged or closed.
- **PR labels:** Add `bump:major`, `bump:minor`, `bump:patch` (or `bump:premajor`, `bump:preminor`, `bump:prepatch`, `bump:prerelease`) to an open release PR to override its version; removing the label reverts to the inferred version.
- **Commit footer:** Add `Release-As: 2.0.0` in a commit body to set an explicit next version.

## Version files

When `files` is omitted, `gh bump` auto-detects and updates these files at each package root:

- **JavaScript / TypeScript / PHP:** `package.json`, `package-lock.json`, `npm-shrinkwrap.json`, `jsr.json`, `deno.json`, `deno.jsonc`, `composer.json`
- **Rust:** `Cargo.toml` (`package.version` or `workspace.package.version`; skips inherited `version.workspace = true`)
- **Python:** `pyproject.toml` (`project.version` or `tool.poetry.version`; skips dynamic versions)
- **Dart / Helm:** `pubspec.yaml`, `Chart.yaml`
- **Plain text:** `VERSION`, `VERSION.txt`, `version.txt`

Both `files` and `extra_files` support glob patterns (e.g. `"packages/*/package.json"`), structured key paths, regex patterns, and inline annotations (`x-gh-bump-version` or `x-release-please-version`):

```yaml
extra_files:
  - path: "packages/*/package.json"
  - path: manifest.json
    key: app.version
  - path: version.go
    pattern: 'const Version = "(?P<version>[^"]+)"'
  - path: Dockerfile
    annotation: true # updates the SemVer on any line containing x-gh-bump-version
```

## Configuration

`.github/bump.yml` is optional and strictly validated (unknown keys are errors).

```yaml
# Tag prefix (default: detected from existing tags, usually "v").
tag_prefix: v

versioning:
  initial: 0.1.0
  prerelease: "" # set e.g. "rc" to make default releases pre-releases
  pre_major:
    breaking: minor # "minor" (default) or "major"
    feature: minor  # "minor" (default) or "patch"

changelog:
  file: CHANGELOG.md
  breaking_title: "⚠ BREAKING CHANGES"
  sections:
    - title: Features
      types: [feat, feature]
    - title: Bug Fixes
      types: [fix]
    - title: Performance Improvements
      types: [perf]
    - title: Reverts
      types: [revert]

# Set `files: []` to disable auto-detection; use `extra_files` to add to it.
# files: [package.json, "packages/*/package.json"]
extra_files: []

hooks:
  # Runs in a scratch worktree before the release PR commit is created.
  post_bump:
    - pnpm install --lockfile-only
  # Runs in a clean checkout of the tagged commit before the release is published.
  post_tag:
    - pnpm install --frozen-lockfile
    - pnpm build
    - pnpm publish --no-git-checks --tag "$GH_BUMP_CHANNEL"

pull_request:
  branch: gh-bump/release # head branch becomes <branch>/<base>
  title: "chore: release"
  labels: [release]
  draft: false

release:
  draft: false
  # latest: true          # override automatic multi-branch latest detection
  # channel: next         # override automatic distribution channel
  # wait: [test.yaml]     # wait for these workflow files to succeed on the release commit (needs actions: read)
  discussion_category: ""
  skip_github_release: false

# Branch-specific overrides (evaluated in order; supports glob patterns).
branches:
  next:
    prerelease: alpha
    channel: next
  "release/*":
    prerelease: ""
```

### Monorepos, dependencies & version groups

Define `packages` keyed by repository-relative directory. Nested packages are automatically excluded from parent packages.

```yaml
packages:
  packages/core: {}
  packages/cli:
    name: cli
    tag_prefix: cli-v # default for non-root packages is "<name>@"
    paths: [shared]   # extra paths whose commits belong to this package
    exclude_paths: [packages/cli/testdata]
    depends_on: [core] # bump cli (at least patch) and list the update when core releases

groups:
  - name: sdk
    mode: fixed       # "fixed" bumps all members together; "linked" aligns changed members
    # tag_prefix: v   # optional on fixed groups: share one git tag & GitHub Release across members
    packages: ["packages/*"]
```

### Maintenance branches & channels

`gh bump` computes `GH_BUMP_LATEST` and `GH_BUMP_CHANNEL` across tags on **all** branches so backporting a fix on an older branch never hijacks `latest`:

- Releasing `v2.1.0` when `v2.0.0` is highest → `GH_BUMP_LATEST=true`, `GH_BUMP_CHANNEL=latest`
- Releasing `v1.2.1` while `v2.0.0` exists → `GH_BUMP_LATEST=false`, `GH_BUMP_CHANNEL=latest-1`
- Releasing `v1.0.1` while `v1.2.0` exists → `GH_BUMP_LATEST=false`, `GH_BUMP_CHANNEL=latest-1.0`
- Releasing `v3.0.0-beta.0` → `GH_BUMP_LATEST=false`, `GH_BUMP_CHANNEL=beta` (or your `branches.<pattern>.channel` override)

### Hook environment variables

Hooks run via `bash -e -o pipefail -c` (or `sh -e -c`) inside the package directory. Values are passed only through the environment:

| Variable | Available in | Description |
| --- | --- | --- |
| `GH_BUMP_VERSION` | `post_bump`, `post_tag` | Release version (e.g. `1.2.0`). |
| `GH_BUMP_TAG` | `post_bump`, `post_tag` | Full git tag (e.g. `v1.2.0`). |
| `GH_BUMP_PREVIOUS_TAG` | `post_bump`, `post_tag` | Previous release tag, or empty for the first release. |
| `GH_BUMP_PACKAGE` | `post_bump`, `post_tag` | Package name (empty in single-package repos). |
| `GH_BUMP_PACKAGE_PATH` | `post_bump`, `post_tag` | Package directory relative to repo root (`.` for root). |
| `GH_BUMP_MAJOR`, `GH_BUMP_MINOR`, `GH_BUMP_PATCH`, `GH_BUMP_PRERELEASE` | `post_bump`, `post_tag` | Parsed SemVer components. |
| `GH_BUMP_SHA` | `post_tag` | Tagged commit SHA. |
| `GH_BUMP_NOTES_FILE` | `post_tag` | Path to a temporary file containing the release notes. |
| `GH_BUMP_RELEASE_URL` | `post_tag` | GitHub Release URL (empty when `skip_github_release: true`). |
| `GH_BUMP_CHANNEL` | `post_tag` | Computed release channel (`latest`, `latest-1`, `beta`, …). |
| `GH_BUMP_LATEST` | `post_tag` | `"true"` if newest stable release across all branches, else `"false"`. |

## GitHub Action

`brc-dd/gh-bump` is a composite GitHub Action. When pinned by tag, commit SHA, or [`gh actions-lock`](https://github.com/github/gh-actions-lock), it installs the matching `gh-bump` release binary automatically.

- **Inputs:** `command` (`auto` | `release` | `pr`, default `auto`), `args` (shared flags), `pr-args` (only `gh bump pr`), `release-args` (only `gh bump release`), `version`, `token`.
- **Outputs:** `ready`, `released`, `releases` (JSON), `tag`, `version`, `channel`, `latest`, `release-id`, `pr-action`, `pr-number`, `pr-url`.

### Workflow recipes

#### CI gate, manual approval, and npm trusted publishing (pnpm)

Configure `release.wait: [test.yaml]` in `.github/bump.yml` so `plan` waits for your existing `Test` workflow on the release commit (without running tests twice) before requesting approval in the `release` environment. Keep caches disabled in the privileged `release` and `pr` jobs to avoid cache poisoning:

```yaml
name: release

on:
  push:
    branches: [main]
  workflow_dispatch:
    inputs:
      bump:
        description: "Optional bump override (patch, minor, major, prepatch, prerelease, or X.Y.Z)"
        type: string
        default: ""

permissions:
  contents: read

jobs:
  plan:
    if: github.event_name == 'push'
    runs-on: ubuntu-latest
    permissions:
      actions: read # required for release.wait
      contents: read
    outputs:
      ready: ${{ steps.check.outputs.ready }}
      version: ${{ steps.check.outputs.version }}
    steps:
      - uses: actions/checkout@v7
        with:
          fetch-depth: 0
          persist-credentials: false
      - id: check
        uses: brc-dd/gh-bump@v0.2.0
        with:
          command: release
          release-args: --dry-run

  release:
    needs: plan
    if: needs.plan.outputs.ready == 'true'
    runs-on: ubuntu-latest
    environment:
      name: npm # configure required reviewers in repository settings
      url: https://www.npmjs.com/package/your-pkg/v/${{ needs.plan.outputs.version }}
    concurrency:
      group: gh-bump-release-${{ github.ref_name }}
      cancel-in-progress: false
    permissions:
      actions: read
      contents: write
      id-token: write # npm / JSR / PyPI trusted publishing
    steps:
      - uses: actions/checkout@v7
        with:
          fetch-depth: 0
          persist-credentials: false
      - uses: pnpm/setup@v3
        with:
          runtime: node@24
          install: false
      - uses: brc-dd/gh-bump@v0.2.0
        with:
          command: release

  pr:
    needs: release
    if: ${{ !cancelled() && needs.release.result != 'failure' }}
    runs-on: ubuntu-latest
    concurrency:
      group: gh-bump-pr-${{ github.ref_name }}
      cancel-in-progress: false
    permissions:
      contents: write
      pull-requests: write
    steps:
      - uses: actions/checkout@v7
        with:
          fetch-depth: 0
          persist-credentials: false
      - uses: pnpm/setup@v3
        with:
          runtime: node@24
          install: false
      - uses: brc-dd/gh-bump@v0.2.0
        with:
          command: pr
          pr-args: ${{ inputs.bump != '' && format('--bump {0}', inputs.bump) || '' }}
```

For **Deno / JSR** publishing, swap the Node/pnpm steps for `denoland/setup-deno@v2` and set `hooks.post_tag: [deno publish]` in `.github/bump.yml` (with `id-token: write` on the `release` job).

#### Draft releases & recovery after a failure

- **Drafts & immutable releases:** Set `release.draft: true` in `.github/bump.yml` when a downstream job needs to upload release assets or build attestations before publishing (required when GitHub's Immutable Releases setting is enabled). Use the `release-id` output to upload assets directly to the draft and publish it via `gh api -X PATCH repos/$REPO/releases/$ID -f tag_name=$TAG -F draft=false`.
- **Re-running after a hook failure:** `gh bump release` creates the tag and a draft release *before* running `post_tag` hooks, and publishes only after every hook succeeds. If a hook fails, fix the issue and re-run the workflow — `gh bump release` detects the unfinished draft, re-runs `post_tag` hooks, and finishes publishing cleanly.

## Sponsors

<p align="center">
  <a href="https://cdn.jsdelivr.net/gh/brc-dd/static/sponsors.svg">
    <img alt="brc-dd's sponsors" src="https://cdn.jsdelivr.net/gh/brc-dd/static/sponsors.svg" />
  </a>
</p>

## License

[MIT](LICENSE)
