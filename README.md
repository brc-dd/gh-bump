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
4. **`gh bump release`** sees the new untagged version in `CHANGELOG.md`, creates the git tag, creates a draft GitHub Release, runs `post_tag` hooks in a clean worktree of that tag, and publishes the release.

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

permissions:
  contents: write
  pull-requests: write

concurrency:
  group: gh-bump-${{ github.ref_name }}
  cancel-in-progress: false

jobs:
  bump:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v7
        with:
          fetch-depth: 0
          persist-credentials: false
      - uses: brc-dd/gh-bump@v0.1.0
```

> **Tip:** Pull requests created with the default `GITHUB_TOKEN` do not trigger other CI workflows. Pass a GitHub App token or PAT via `token:` if you want checks to run on release PRs.

## Commands

All commands accept `--config <file>` (default `.github/bump.yml` or `.github/bump.yaml`), repeatable `--package <name|path>`, and `--format json`.

| Command | What it does |
| --- | --- |
| `gh bump version` | Print the next inferred version (`--current`, `--write`, `--bump`, `--prerelease`, `--format json`). |
| `gh bump changelog` | Generate markdown release notes (`--write`, `--tag`, `--from`, `--all`, `--offline`, `--format json`). |
| `gh bump pr` | Open, update, or close the release pull request (`--base`, `--bump`, `--prerelease`, `--dry-run`, `--format json`). |
| `gh bump release` | Tag, run `post_tag` hooks, and publish ready releases (`--base`, `--skip-hooks`, `--dry-run`, `--format json`). |
| `gh bump init` | Scaffold `.github/bump.yml` (with monorepo auto-detection) and `.github/workflows/bump.yml`. |

### Local examples

```sh
# See what the next version would be
gh bump version

# Preview release notes without calling GitHub
gh bump changelog --offline

# Preview the release PR without touching GitHub
gh bump pr --dry-run

# Cut a release candidate
gh bump pr --prerelease rc

# Release whatever is ready in CHANGELOG.md
gh bump release
```

## Versioning & overrides

Versions follow strict SemVer 2.0.0 (`MAJOR.MINOR.PATCH`), ignoring floating tags like `v1`.

- **From commits:** `BREAKING CHANGE:` / `!` → major (minor while `0.x` by default), `feat` → minor, other listed types (`fix`, `perf`, `revert`) → patch. Reverted commits cancel out with their reverts.
- **PR labels:** Add `bump:major`, `bump:minor`, or `bump:patch` to an open release PR to override its bump size on the next run.
- **Commit footer:** Add `Release-As: 2.0.0` in a commit body to set an explicit next version.
- **Stale PR protection:** If new user-facing commits land on the base branch before a release PR is merged, `gh bump release` refuses to tag an incomplete release and `gh bump pr` re-prepares it automatically.

## Version files

When `files` is omitted, `gh bump` auto-detects and updates these files at each package root:

- **JavaScript / TypeScript / PHP:** `package.json`, `package-lock.json`, `npm-shrinkwrap.json`, `jsr.json`, `deno.json`, `deno.jsonc`, `composer.json`
- **Rust:** `Cargo.toml` (`package.version` or `workspace.package.version`; skips inherited `version.workspace = true`)
- **Python:** `pyproject.toml` (`project.version` or `tool.poetry.version`; skips dynamic versions)
- **Dart / Helm:** `pubspec.yaml`, `Chart.yaml`
- **Plain text:** `VERSION`, `VERSION.txt`, `version.txt`

To update additional files alongside auto-detected manifests, use `extra_files` with a structured key path, a regex pattern, or inline comment annotations (`x-gh-bump-version` or `x-release-please-version`):

```yaml
extra_files:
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
# files: [package.json]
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
  discussion_category: ""
  skip_github_release: false

# Branch-specific overrides (evaluated in order; supports glob patterns).
branches:
  next:
    prerelease: beta
  "release/*":
    prerelease: ""
```

### Monorepos & version groups

Define `packages` keyed by repository-relative directory. Nested packages are automatically excluded from parent packages.

```yaml
packages:
  packages/core: {}
  packages/cli:
    name: cli
    tag_prefix: cli-v # default for non-root packages is "<name>@"
    paths: [shared]   # extra paths whose commits belong to this package
    exclude_paths: [packages/cli/testdata]

groups:
  - name: sdk
    mode: fixed # "fixed" bumps all members together; "linked" aligns changed members
    packages: ["packages/*"]
```

### Maintenance branches & channels

`gh bump` computes `GH_BUMP_LATEST` and `GH_BUMP_CHANNEL` across tags on **all** branches so backporting a fix on an older branch never hijacks `latest`:

- Releasing `v2.1.0` when `v2.0.0` is highest → `GH_BUMP_LATEST=true`, `GH_BUMP_CHANNEL=latest`
- Releasing `v1.2.1` while `v2.0.0` exists → `GH_BUMP_LATEST=false`, `GH_BUMP_CHANNEL=latest-1`
- Releasing `v1.0.1` while `v1.2.0` exists → `GH_BUMP_LATEST=false`, `GH_BUMP_CHANNEL=latest-1.0`
- Releasing `v3.0.0-beta.0` → `GH_BUMP_LATEST=false`, `GH_BUMP_CHANNEL=beta`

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

### Composite action (`brc-dd/gh-bump`)

Use the composite action in your own workflow when publishing needs repository secrets or OIDC trusted publishing (npm, PyPI, etc.):

- **Inputs:** `command` (`auto` | `release` | `pr`, default `auto`), `args`, `version`, `token`.
- **Outputs:** `ready`, `released`, `releases` (JSON), `tag`, `version`, `channel`, `latest`, `pr-action`, `pr-number`, `pr-url`.

### Reusable workflow

For repositories that don't need custom publishing secrets (or want a GitHub Environment approval gate before releasing):

```yaml
jobs:
  bump:
    uses: brc-dd/gh-bump/.github/workflows/bump.yml@v0.1.0
    with:
      environment: release # optional approval environment
    permissions:
      contents: write
      pull-requests: write
```

## License

[MIT](LICENSE)
