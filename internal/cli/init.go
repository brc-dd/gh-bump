package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/brc-dd/gh-bump/internal/git"
	"github.com/brc-dd/gh-bump/internal/versionfile"
)

type initFlags struct {
	force        bool
	dryRun       bool
	configOnly   bool
	workflowOnly bool
}

func newInitCmd() *cobra.Command {
	var flags initFlags
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Scaffold .github/bump.yml and a release workflow",
		Long: `Create a starter .github/bump.yml (auto-detecting monorepo packages under
packages/, crates/, apps/, or libs/) and .github/workflows/bump.yml using the
gh-bump GitHub Action.`,
		Example: `  gh bump init
  gh bump init --dry-run
  gh bump init --config-only`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runInit(cmd, flags)
		},
	}
	f := cmd.Flags()
	f.BoolVar(&flags.force, "force", false, "Overwrite existing files")
	f.BoolVar(&flags.dryRun, "dry-run", false, "Print generated files without writing them")
	f.BoolVar(&flags.configOnly, "config-only", false, "Only create .github/bump.yml")
	f.BoolVar(&flags.workflowOnly, "workflow-only", false, "Only create .github/workflows/bump.yml")
	cmd.MarkFlagsMutuallyExclusive("config-only", "workflow-only")
	return cmd
}

func runInit(cmd *cobra.Command, flags initFlags) error {
	repo, err := git.Open(cmd.Context(), "")
	if err != nil {
		return err
	}
	branch, err := repo.CurrentBranch(cmd.Context())
	if err != nil || branch == "" {
		branch = "main"
	}

	pkgs := discoverPackages(repo.Root())
	cfgContent := renderInitConfig(pkgs)
	wfContent := renderInitWorkflow(branch)

	type target struct {
		rel     string
		content string
	}
	var targets []target
	if !flags.workflowOnly {
		targets = append(targets, target{".github/bump.yml", cfgContent})
	}
	if !flags.configOnly {
		targets = append(targets, target{".github/workflows/bump.yml", wfContent})
	}

	for _, t := range targets {
		abs := filepath.Join(repo.Root(), filepath.FromSlash(t.rel))
		if flags.dryRun {
			fmt.Fprintf(cmd.OutOrStdout(), "# %s\n%s\n", t.rel, t.content)
			continue
		}
		if !flags.force {
			if _, err := os.Stat(abs); err == nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "Skipped %s (already exists; pass --force to overwrite)\n", t.rel)
				continue
			} else if !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(abs, []byte(t.content), 0o644); err != nil {
			return err
		}
		fmt.Fprintf(cmd.ErrOrStderr(), "Created %s\n", t.rel)
	}
	return nil
}

// discoverPackages checks common monorepo directories for packages with version files.
func discoverPackages(root string) []string {
	var found []string
	for _, parent := range []string{"packages", "crates", "apps", "libs"} {
		entries, err := os.ReadDir(filepath.Join(root, parent))
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			dir := filepath.Join(root, parent, e.Name())
			if specs, err := versionfile.Detect(os.DirFS(dir)); err == nil && len(specs) > 0 {
				found = append(found, parent+"/"+e.Name())
			}
		}
	}
	slices.Sort(found)
	return found
}

func renderInitConfig(packages []string) string {
	var b strings.Builder
	b.WriteString("# Configuration for gh-bump. All settings are optional.\n\n")
	if len(packages) > 0 {
		b.WriteString("packages:\n")
		for _, p := range packages {
			fmt.Fprintf(&b, "  %s: {}\n", p)
		}
		b.WriteString("\n")
	}
	b.WriteString(`# versioning:
#   initial: 0.1.0
#   pre_major:
#     breaking: minor
#     feature: minor

# branches:
#   next:
#     prerelease: beta

# hooks:
#   post_bump: []
#   post_tag: []
`)
	return b.String()
}

func renderInitWorkflow(branch string) string {
	ref := buildVersion()
	if !strings.HasPrefix(ref, "v") {
		ref = "main"
	}
	return fmt.Sprintf(`name: bump

on:
  push:
    branches: [%s]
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
      - uses: brc-dd/gh-bump@%s
        with:
          command: ${{ github.event_name == 'pull_request' && 'pr' || 'auto' }}
`, branch, ref)
}
