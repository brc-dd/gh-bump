package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/brc-dd/gh-bump/internal/config"
	"github.com/brc-dd/gh-bump/internal/release"
	"github.com/brc-dd/gh-bump/internal/version"
)

type versionFlags struct {
	packages   []string
	prerelease string
	bump       string
	to         string
	current    bool
	write      bool
	format     string
}

func newVersionCmd(env Env) *cobra.Command {
	var flags versionFlags
	cmd := &cobra.Command{
		Use:   "version",
		Short: "Print the next version or update version files",
		Long: `Compute the next semantic version from Conventional Commits since the latest
reachable release tag, or print the current version with --current.

Use --bump to override the inferred increment with a keyword (patch, minor,
major, prepatch, preminor, premajor, prerelease) or an explicit SemVer version.
Use --write to update auto-detected or configured version files in place.`,
		Example: `  gh bump version
  gh bump version --current
  gh bump version --write
  gh bump version --bump preminor --prerelease rc
  gh bump version --bump 1.6.0 --format json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runVersion(cmd, env, flags)
		},
	}
	f := cmd.Flags()
	f.StringArrayVar(&flags.packages, "package", nil, "Filter to package `name` or path (repeatable)")
	f.StringVar(&flags.prerelease, "prerelease", "", "Pre-release `identifier` (e.g. rc, beta); empty for stable")
	f.StringVar(&flags.bump, "bump", "", "Override bump: `patch|minor|major|prepatch|preminor|premajor|prerelease|<semver>`")
	f.StringVar(&flags.to, "to", "", "Target `revision` instead of HEAD")
	f.BoolVar(&flags.current, "current", false, "Print the latest released version instead of the next")
	f.BoolVarP(&flags.write, "write", "w", false, "Write the next version into version files")
	f.StringVar(&flags.format, "format", "text", "Output `format`: text or json")
	cmd.MarkFlagsMutuallyExclusive("current", "write")
	return cmd
}

type versionOutput struct {
	Package string   `json:"package"`
	Path    string   `json:"path"`
	Current string   `json:"current,omitempty"`
	Next    string   `json:"next,omitempty"`
	Tag     string   `json:"tag,omitempty"`
	Bump    string   `json:"bump,omitempty"`
	Files   []string `json:"files,omitempty"`
}

func runVersion(cmd *cobra.Command, env Env, flags versionFlags) error {
	ctx := cmd.Context()
	if flags.format != "text" && flags.format != "json" {
		return fmt.Errorf("unknown format %q: want text or json", flags.format)
	}
	bump, err := version.ParseBump(flags.bump)
	if err != nil {
		return err
	}
	s, err := openSession(cmd, env, "", accessLocal)
	if err != nil {
		return err
	}
	packages, err := release.SelectPackages(s.config.ResolvePackages(), flags.packages)
	if err != nil {
		return err
	}

	target := flags.to
	if target == "" {
		target = "HEAD"
	}
	merged, err := s.repo.Tags(ctx, target)
	if err != nil {
		return err
	}
	tagNames := make([]string, len(merged))
	for i, t := range merged {
		tagNames[i] = t.Name
	}

	wsOpts := release.WorkspaceOptions{
		Target: flags.to,
		Branch: s.currentBranch(cmd),
		Bump:   bump,
		Named:  len(flags.packages) > 0,
		Now:    env.Now(),
	}
	if cmd.Flags().Changed("prerelease") {
		wsOpts.Prerelease = &flags.prerelease
	}
	plans, err := s.planner().PlanWorkspace(ctx, s.config, packages, wsOpts)
	if err != nil {
		return err
	}
	byPath := make(map[string]release.PackagePlan, len(plans))
	for _, pp := range plans {
		byPath[pp.Package.Path] = pp
	}

	outputs := make([]versionOutput, 0, len(packages))
	for _, pkg := range packages {
		out := versionOutput{Package: pkg.Name, Path: pkg.Path}
		if latest, ok := version.LatestTag(tagNames, release.TagPrefix(pkg, tagNames), false, nil); ok {
			if parsed, ok := version.ParseTag(latest); ok {
				out.Current = parsed.Version.String()
			}
		}
		if pp, ok := byPath[pkg.Path]; ok {
			out.Next = pp.Version()
			out.Tag = pp.Tag()
			if pp.Plan.Bump != version.None {
				out.Bump = pp.Plan.Bump.String()
			}
			if flags.write {
				written, found, err := release.WriteVersionFiles(s.repo.Root(), pkg, out.Next)
				if err != nil {
					return err
				}
				out.Files = written
				for _, file := range written {
					fmt.Fprintf(cmd.ErrOrStderr(), "Wrote %s to %s\n", out.Next, file)
				}
				if found == 0 {
					fmt.Fprintf(cmd.ErrOrStderr(), "%s: no version files found\n", pkgLabel(pkg))
				} else if len(written) == 0 {
					fmt.Fprintf(cmd.ErrOrStderr(), "%s: version files already at %s\n", pkgLabel(pkg), out.Next)
				}
			}
		}
		outputs = append(outputs, out)
	}

	if flags.format == "json" {
		return writeJSON(cmd.OutOrStdout(), outputs)
	}
	printed := false
	for _, out := range outputs {
		v := out.Next
		if flags.current {
			v = out.Current
		}
		if v == "" {
			continue
		}
		printed = true
		if out.Package == "" {
			fmt.Fprintln(cmd.OutOrStdout(), v)
		} else {
			fmt.Fprintln(cmd.OutOrStdout(), out.Package, v)
		}
	}
	if !printed && !flags.current {
		fmt.Fprintln(cmd.ErrOrStderr(), "Nothing to release.")
	}
	return nil
}

func pkgLabel(pkg config.Package) string {
	if pkg.Name == "" {
		return "package"
	}
	return pkg.Name
}
