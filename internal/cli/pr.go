package cli

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/brc-dd/gh-bump/internal/release"
	"github.com/brc-dd/gh-bump/internal/version"
)

type prFlags struct {
	repo       string
	base       string
	packages   []string
	prerelease string
	bump       string
	dryRun     bool
	format     string
}

func newPRCmd(env Env) *cobra.Command {
	var flags prFlags
	cmd := &cobra.Command{
		Use:   "pr",
		Short: "Open or update the release pull request",
		Long: `Open, update, or close the release pull request for the target branch.

The release commit is built on top of the base branch tip in a temporary
worktree with bumped version files, updated CHANGELOG.md, and post_bump hook
outputs, then committed via the GitHub API. Explicit --bump and --prerelease
overrides are preserved across updates until the PR is merged or closed.`,
		Example: `  gh bump pr
  gh bump pr --dry-run
  gh bump pr --bump minor
  gh bump pr --prerelease rc --format json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runPR(cmd, env, flags)
		},
	}
	f := cmd.Flags()
	f.StringVarP(&flags.repo, "repo", "R", "", "Target repository as `[HOST/]OWNER/REPO`")
	f.StringVar(&flags.base, "base", "", "Base `branch` for the release PR (default: current branch)")
	f.StringArrayVar(&flags.packages, "package", nil, "Filter to package `name` or path (repeatable)")
	f.StringVar(&flags.prerelease, "prerelease", "", "Pre-release `identifier` (e.g. rc, beta); empty for stable")
	f.StringVar(&flags.bump, "bump", "", "Override bump: `patch|minor|major|prepatch|preminor|premajor|prerelease|<semver>`")
	f.BoolVar(&flags.dryRun, "dry-run", false, "Preview without modifying GitHub")
	f.StringVar(&flags.format, "format", "text", "Output `format`: text or json")
	return cmd
}

type prReleaseItem struct {
	Package string `json:"package"`
	Path    string `json:"path"`
	Tag     string `json:"tag"`
	Version string `json:"version"`
}

type prOutput struct {
	Action   string          `json:"action"`
	PRNumber int             `json:"pr_number,omitempty"`
	PRURL    string          `json:"pr_url,omitempty"`
	Title    string          `json:"title,omitempty"`
	Body     string          `json:"body,omitempty"`
	Waiting  []string        `json:"waiting,omitempty"`
	Releases []prReleaseItem `json:"releases"`
}

func runPR(cmd *cobra.Command, env Env, flags prFlags) error {
	ctx := cmd.Context()
	if flags.format != "text" && flags.format != "json" {
		return fmt.Errorf("unknown format %q: want text or json", flags.format)
	}
	bump, err := version.ParseBump(flags.bump)
	if err != nil {
		return err
	}
	s, err := openSession(cmd, env, flags.repo, accessOnline)
	if err != nil {
		return err
	}
	base, err := s.requireBranch(cmd, flags.base, "release into")
	if err != nil {
		return err
	}

	stderr := cmd.ErrOrStderr()
	runner := &release.PRRunner{
		Git:     s.repo,
		API:     s.github,
		Planner: s.planner(),
		Config:  s.config,
		Log:     stderr,
	}
	opts := release.PROptions{
		Base:     base,
		Packages: flags.packages,
		Bump:     bump,
		DryRun:   flags.dryRun,
		Now:      env.Now(),
	}
	if cmd.Flags().Changed("prerelease") {
		opts.Prerelease = &flags.prerelease
	}
	res, err := runner.Run(ctx, opts)
	if err != nil {
		return err
	}

	tags := make([]string, len(res.Releases))
	items := make([]prReleaseItem, len(res.Releases))
	for i, rel := range res.Releases {
		tags[i] = rel.Tag()
		items[i] = prReleaseItem{
			Package: rel.Package.Name,
			Path:    rel.Package.Path,
			Tag:     rel.Tag(),
			Version: rel.Version(),
		}
	}
	what := strings.Join(tags, ", ")
	for _, w := range res.Waiting {
		fmt.Fprintf(stderr, "%s is merged and waiting to be released; run `gh bump release`.\n", w)
	}

	out := prOutput{
		Action:   res.Action,
		Title:    res.Title,
		Body:     res.Body,
		Waiting:  res.Waiting,
		Releases: items,
	}
	if res.Pull != nil {
		out.PRNumber = res.Pull.Number
		out.PRURL = res.Pull.URL
	}

	if flags.format == "json" {
		if err := writeJSON(cmd.OutOrStdout(), out); err != nil {
			return err
		}
	} else if flags.dryRun {
		switch res.Action {
		case release.ActionCreated:
			fmt.Fprintf(stderr, "Would open release PR for %s.\n", what)
			fmt.Fprintf(cmd.OutOrStdout(), "%s\n\n%s", res.Title, res.Body)
		case release.ActionUpdated:
			fmt.Fprintf(stderr, "Would update release PR for %s.\n", what)
			fmt.Fprintf(cmd.OutOrStdout(), "%s\n\n%s", res.Title, res.Body)
		case release.ActionClosed:
			fmt.Fprintf(stderr, "Would close PR #%d: nothing left to release.\n", res.Pull.Number)
		case release.ActionNone:
			fmt.Fprintln(stderr, "Nothing to release.")
		}
	} else {
		switch res.Action {
		case release.ActionCreated:
			fmt.Fprintf(stderr, "Opened PR #%d for %s.\n", res.Pull.Number, what)
		case release.ActionUpdated:
			fmt.Fprintf(stderr, "Updated PR #%d for %s.\n", res.Pull.Number, what)
		case release.ActionUnchanged:
			fmt.Fprintf(stderr, "PR #%d for %s is up to date.\n", res.Pull.Number, what)
		case release.ActionClosed:
			fmt.Fprintf(stderr, "Closed PR #%d: nothing left to release.\n", res.Pull.Number)
		case release.ActionNone:
			fmt.Fprintln(stderr, "Nothing to release.")
		}
		if res.Pull != nil && res.Action != release.ActionClosed {
			fmt.Fprintln(cmd.OutOrStdout(), res.Pull.URL)
		}
	}

	if flags.dryRun {
		return nil
	}
	ghOutputs := []string{"action", res.Action}
	if res.Pull != nil {
		ghOutputs = append(ghOutputs, "pr_number", strconv.Itoa(res.Pull.Number), "pr_url", res.Pull.URL)
	}
	return setOutputs(ghOutputs...)
}
