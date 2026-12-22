package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/brc-dd/gh-bump/internal/changelog"
	"github.com/brc-dd/gh-bump/internal/config"
	"github.com/brc-dd/gh-bump/internal/git"
	"github.com/brc-dd/gh-bump/internal/release"
	"github.com/brc-dd/gh-bump/internal/version"
)

type changelogFlags struct {
	repo         string
	packages     []string
	prerelease   string
	bump         string
	tag          string
	from         string
	to           string
	all          bool
	tagPrefix    string
	paths        []string
	excludePaths []string
	offline      bool
	write        bool
	file         string
	format       string
}

func newChangelogCmd(env Env) *cobra.Command {
	var flags changelogFlags
	cmd := &cobra.Command{
		Use:   "changelog",
		Short: "Generate release notes or update CHANGELOG.md",
		Long: `Generate Markdown release notes from Conventional Commits, enriched with pull
request numbers and closed issues from GitHub (or locally with --offline).

Use --write to splice the generated section into CHANGELOG.md while preserving
earlier sections and manual edits to published pre-releases. Use --all to
regenerate every release from the beginning of git history.`,
		Example: `  gh bump changelog
  gh bump changelog --tag v2.0.0 --write
  gh bump changelog --all --write
  gh bump changelog --offline --format json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runChangelog(cmd, env, flags)
		},
	}
	f := cmd.Flags()
	f.StringVarP(&flags.repo, "repo", "R", "", "Target repository as `[HOST/]OWNER/REPO`")
	f.StringArrayVar(&flags.packages, "package", nil, "Filter to package `name` or path (repeatable)")
	f.StringVar(&flags.tag, "tag", "", "Describe release with this `tag` (default: next inferred release)")
	f.StringVar(&flags.from, "from", "", "Start after this `revision` (default: previous release tag)")
	f.StringVar(&flags.to, "to", "", "Target `revision` for untagged release (default: HEAD)")
	f.BoolVar(&flags.all, "all", false, "Describe every release from the start of history")
	f.StringVar(&flags.prerelease, "prerelease", "", "Pre-release `identifier` (e.g. rc, beta); empty for stable")
	f.StringVar(&flags.bump, "bump", "", "Override bump: `patch|minor|major|prepatch|preminor|premajor|prerelease|<semver>`")
	f.StringVar(&flags.tagPrefix, "tag-prefix", "", "Tag `prefix` before version (default: detected)")
	f.StringArrayVar(&flags.paths, "path", nil, "Limit commits to `path` (repeatable)")
	f.StringArrayVar(&flags.excludePaths, "exclude-path", nil, "Exclude commits touching only `path` (repeatable)")
	f.BoolVar(&flags.offline, "offline", false, "Skip GitHub API lookups")
	f.BoolVarP(&flags.write, "write", "w", false, "Update changelog file(s) instead of printing markdown")
	f.StringVar(&flags.file, "file", "", "Changelog `file` for --write (single package only)")
	f.StringVar(&flags.format, "format", "markdown", "Output `format`: markdown or json")
	cmd.MarkFlagsMutuallyExclusive("from", "all")
	cmd.MarkFlagsMutuallyExclusive("tag", "prerelease")
	cmd.MarkFlagsMutuallyExclusive("tag", "bump")
	return cmd
}

type changelogOutput struct {
	Repository string                   `json:"repository"`
	Package    string                   `json:"package,omitempty"`
	Path       string                   `json:"path"`
	Bump       string                   `json:"bump,omitempty"`
	Notes      string                   `json:"notes"`
	Releases   []release.PlannedRelease `json:"releases"`
}

func runChangelog(cmd *cobra.Command, env Env, flags changelogFlags) error {
	ctx := cmd.Context()
	if flags.format != "markdown" && flags.format != "json" {
		return fmt.Errorf("unknown format %q: want markdown or json", flags.format)
	}
	bump, err := version.ParseBump(flags.bump)
	if err != nil {
		return err
	}

	mode := accessOnline
	if flags.offline {
		mode = accessLinked
	}
	s, err := openSession(cmd, env, flags.repo, mode)
	if err != nil {
		if mode == accessOnline && !errors.Is(err, errRepoResolve) {
			return fmt.Errorf("%w (or pass --offline to run from git alone)", err)
		}
		return err
	}

	pkgs, err := resolveChangelogPackages(cmd, s, flags)
	if err != nil {
		return err
	}
	if len(pkgs) > 1 && (flags.file != "" || flags.tag != "") {
		return errors.New("--file and --tag can only be used with a single package")
	}

	outputs := make([]changelogOutput, 0, len(pkgs))
	for _, pkg := range pkgs {
		opts := release.PlanOptionsFor(s.config, pkg)
		opts.Tag = flags.tag
		opts.From = flags.from
		opts.All = flags.all
		opts.Target = flags.to
		opts.Now = env.Now()
		opts.Bump = bump
		opts.Prerelease = s.config.Prerelease(s.currentBranch(cmd))
		if cmd.Flags().Changed("prerelease") {
			opts.Prerelease = flags.prerelease
		}

		plan, err := s.planner().Plan(ctx, opts)
		if errors.Is(err, release.ErrNoChanges) {
			if len(pkgs) == 1 {
				fmt.Fprintf(cmd.ErrOrStderr(), "Nothing to release: %v.\n", err)
			}
			continue
		}
		if err != nil {
			if pkg.Name != "" {
				return fmt.Errorf("%s: %w", pkg.Name, err)
			}
			return err
		}

		if flags.write {
			targetFile := flags.file
			if targetFile == "" {
				targetFile = filepath.Join(s.repo.Root(), filepath.FromSlash(pkg.ChangelogFile))
			}
			changed, err := spliceChangelogFile(targetFile, plan.Sections(), !flags.all)
			if err != nil {
				return err
			}
			if changed {
				fmt.Fprintf(cmd.ErrOrStderr(), "Updated %s for %s\n", displayPath(targetFile), plan.Latest().Tag)
			} else {
				fmt.Fprintf(cmd.ErrOrStderr(), "%s already up to date for %s\n", displayPath(targetFile), plan.Latest().Tag)
			}
		}

		out := changelogOutput{
			Repository: s.remote.NameWithOwner(),
			Package:    pkg.Name,
			Path:       pkg.Path,
			Notes:      plan.Notes(),
			Releases:   plan.Releases,
		}
		if plan.Bump != version.None {
			out.Bump = plan.Bump.String()
		}
		outputs = append(outputs, out)
	}

	if flags.format == "json" {
		return writeJSON(cmd.OutOrStdout(), outputs)
	}
	if flags.write {
		return nil
	}
	if len(outputs) == 0 && len(pkgs) > 1 {
		fmt.Fprintln(cmd.ErrOrStderr(), "Nothing to release.")
		return nil
	}
	for i, out := range outputs {
		if i > 0 {
			fmt.Fprintln(cmd.OutOrStdout())
		}
		if len(outputs) > 1 && out.Package != "" {
			fmt.Fprintf(cmd.OutOrStdout(), "# %s\n\n", out.Package)
		}
		fmt.Fprint(cmd.OutOrStdout(), out.Notes)
	}
	return nil
}

func resolveChangelogPackages(cmd *cobra.Command, s *session, flags changelogFlags) ([]config.Package, error) {
	all := s.config.ResolvePackages()
	adHoc := len(flags.paths)+len(flags.excludePaths) > 0 || cmd.Flags().Changed("tag-prefix")

	var pkgs []config.Package
	if len(flags.packages) == 0 && len(all) > 1 && adHoc {
		pkgs = []config.Package{{Path: ".", ChangelogFile: s.config.ChangelogFile()}}
	} else {
		var err error
		if pkgs, err = release.SelectPackages(all, flags.packages); err != nil {
			return nil, err
		}
	}

	if adHoc {
		if len(pkgs) > 1 {
			return nil, errors.New("--path, --exclude-path, and --tag-prefix require a single package")
		}
		inc, err := toRepoPathspecs(s.repo, flags.paths)
		if err != nil {
			return nil, err
		}
		exc, err := toRepoPathspecs(s.repo, flags.excludePaths)
		if err != nil {
			return nil, err
		}
		if len(inc)+len(exc) > 0 {
			pkgs[0].Paths, pkgs[0].ExcludePaths = inc, exc
		}
		if cmd.Flags().Changed("tag-prefix") {
			pkgs[0].TagPrefix = &flags.tagPrefix
		}
	}
	return pkgs, nil
}

func toRepoPathspecs(repo *git.Repo, paths []string) ([]string, error) {
	specs := make([]string, 0, len(paths))
	for _, p := range paths {
		if strings.HasPrefix(p, ":") {
			specs = append(specs, p)
			continue
		}
		full := p
		if filepath.IsAbs(p) {
			if resolved, err := filepath.EvalSymlinks(p); err == nil {
				full = resolved
			}
		} else {
			full = filepath.Join(repo.Root(), filepath.FromSlash(repo.Prefix()), p)
		}
		rel, err := filepath.Rel(repo.Root(), full)
		if err != nil || !filepath.IsLocal(rel) {
			return nil, fmt.Errorf("path %q is outside repository", p)
		}
		specs = append(specs, filepath.ToSlash(rel))
	}
	return specs, nil
}

func spliceChangelogFile(filePath string, sections []changelog.Section, preservePre bool) (bool, error) {
	if resolved, err := filepath.EvalSymlinks(filePath); err == nil {
		filePath = resolved
	}
	mode := fs.FileMode(0o644)
	existing, err := os.ReadFile(filePath)
	switch {
	case err == nil:
		if info, sErr := os.Stat(filePath); sErr == nil {
			mode = info.Mode().Perm()
		}
	case errors.Is(err, fs.ErrNotExist):
	default:
		return false, err
	}
	if preservePre {
		sections = changelog.FilterExistingPrereleases(string(existing), sections)
	}
	updated := changelog.Splice(string(existing), sections)
	if err == nil && updated == string(existing) {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(filePath), 0o755); err != nil {
		return false, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(filePath), "."+filepath.Base(filePath)+".*.tmp")
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(updated); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	return true, os.Rename(tmp.Name(), filePath)
}

func displayPath(p string) string {
	wd, err := os.Getwd()
	if err != nil {
		return p
	}
	if resolved, err := filepath.EvalSymlinks(wd); err == nil {
		wd = resolved
	}
	if rel, err := filepath.Rel(wd, p); err == nil && filepath.IsLocal(rel) {
		return rel
	}
	return p
}
