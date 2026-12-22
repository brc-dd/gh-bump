package cli

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/brc-dd/gh-bump/internal/release"
)

type releaseFlags struct {
	repo      string
	base      string
	to        string
	packages  []string
	wait      []string
	skipWait  bool
	skipHooks bool
	dryRun    bool
	format    string
}

func newReleaseCmd(env Env) *cobra.Command {
	var flags releaseFlags
	cmd := &cobra.Command{
		Use:   "release",
		Short: "Tag and publish releases ready in the changelog",
		Long: `Find any version recorded in CHANGELOG.md that does not yet have a git tag,
create an annotated tag on GitHub, create a draft GitHub Release, run post_tag
hooks in a clean checkout of the tagged commit, and publish the release.

Safe to re-run after a hook failure: an existing unfinished draft release is
resumed automatically.`,
		Example: `  gh bump release
  gh bump release --dry-run
  gh bump release --skip-hooks
  gh bump release --format json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runRelease(cmd, env, flags)
		},
	}
	f := cmd.Flags()
	f.StringVarP(&flags.repo, "repo", "R", "", "Target repository as `[HOST/]OWNER/REPO`")
	f.StringVar(&flags.base, "base", "", "Base `branch` to release from (default: current branch)")
	f.StringVar(&flags.to, "to", "", "Target `revision` (default: HEAD)")
	f.StringArrayVar(&flags.packages, "package", nil, "Filter to package `name` or path (repeatable)")
	f.StringArrayVar(&flags.wait, "wait", nil, "Wait for GitHub Actions `workflow` file to succeed on the release commit (repeatable)")
	f.BoolVar(&flags.skipWait, "skip-wait", false, "Skip waiting for configured release.wait workflows")
	f.BoolVar(&flags.skipHooks, "skip-hooks", false, "Skip post_tag hooks")
	f.BoolVar(&flags.dryRun, "dry-run", false, "Preview without tagging or publishing")
	f.StringVar(&flags.format, "format", "text", "Output `format`: text or json")
	cmd.MarkFlagsMutuallyExclusive("wait", "skip-wait")
	return cmd
}

func runRelease(cmd *cobra.Command, env Env, flags releaseFlags) error {
	if flags.format != "text" && flags.format != "json" {
		return fmt.Errorf("unknown format %q: want text or json", flags.format)
	}
	s, err := openSession(cmd, env, flags.repo, accessOnline)
	if err != nil {
		return err
	}
	base, err := s.requireBranch(cmd, flags.base, "release from")
	if err != nil {
		return err
	}

	stderr := cmd.ErrOrStderr()
	planner := &release.Planner{Git: s.repo, Repo: s.remote}
	runner := &release.Releaser{
		Git:     s.repo,
		API:     s.github,
		Planner: planner,
		Config:  s.config,
		Repo:    s.remote,
		Log:     stderr,
	}
	published, runErr := runner.Run(cmd.Context(), release.ReleaseOptions{
		Base:      base,
		Target:    flags.to,
		Packages:  flags.packages,
		Wait:      flags.wait,
		SkipWait:  flags.skipWait,
		SkipHooks: flags.skipHooks,
		DryRun:    flags.dryRun,
	})

	for _, rel := range published {
		switch {
		case flags.dryRun:
			fmt.Fprintf(stderr, "Would release %s at %s.\n", rel.Tag, rel.SHA[:min(7, len(rel.SHA))])
		case rel.Draft:
			fmt.Fprintf(stderr, "Tagged %s (draft release): %s\n", rel.Tag, rel.URL)
		case rel.URL == "":
			fmt.Fprintf(stderr, "Tagged %s.\n", rel.Tag)
		default:
			fmt.Fprintf(stderr, "Released %s: %s\n", rel.Tag, rel.URL)
		}
	}
	if len(published) == 0 && runErr == nil {
		fmt.Fprintln(stderr, "Nothing to release.")
	}

	if published == nil {
		published = []release.PublishedRelease{}
	}
	if flags.format == "json" {
		if err := writeJSON(cmd.OutOrStdout(), published); err != nil {
			return errors.Join(runErr, err)
		}
	} else {
		for _, rel := range published {
			fmt.Fprintln(cmd.OutOrStdout(), rel.Tag)
		}
	}

	encoded, err := json.Marshal(published)
	if err != nil {
		return errors.Join(runErr, err)
	}
	var outputs []string
	if flags.dryRun {
		outputs = []string{"ready", fmt.Sprint(len(published) > 0), "releases", string(encoded)}
	} else {
		outputs = []string{"released", fmt.Sprint(len(published) > 0), "releases", string(encoded)}
	}
	if len(published) > 0 {
		first := published[0]
		outputs = append(outputs,
			"tag", first.Tag,
			"version", first.Version,
			"channel", first.Channel,
			"latest", fmt.Sprint(first.Latest),
		)
		if first.ID != 0 {
			outputs = append(outputs, "release_id", fmt.Sprint(first.ID))
		}
	}
	return errors.Join(runErr, setOutputs(outputs...))
}
