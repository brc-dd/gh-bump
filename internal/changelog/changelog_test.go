package changelog_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/brc-dd/gh-bump/internal/changelog"
	"github.com/brc-dd/gh-bump/internal/commit"
	"github.com/brc-dd/gh-bump/internal/github"
)

func TestResolveReverts(t *testing.T) {
	// Newest first: reapply -> revert -> original.
	items := []changelog.Revertible{
		{SHA: "3333333", Header: `Reapply "feat: add cache"`, Reverts: &commit.Revert{Header: `Revert "feat: add cache"`, SHA: "2222222"}},
		{SHA: "2222222", Header: `Revert "feat: add cache"`, Reverts: &commit.Revert{Header: "feat: add cache", SHA: "1111111"}},
		{SHA: "1111111", Header: "feat: add cache"},
	}
	got := changelog.ResolveReverts(items)
	want := []bool{false, false, true}
	if !slices.Equal(got, want) {
		t.Errorf("reapply chain = %v, want %v", got, want)
	}

	// Reverting a commit in range hides both; reverting an older commit stays visible.
	items = []changelog.Revertible{
		{SHA: "ccccccc", Header: `Revert "feat: old"`, Reverts: &commit.Revert{Header: "feat: old", SHA: "9999999"}},
		{SHA: "bbbbbbb", Header: `Revert "fix: typo"`, Reverts: &commit.Revert{Header: "fix: typo", SHA: "aaaaaaa"}},
		{SHA: "aaaaaaa", Header: "fix: typo"},
	}
	got = changelog.ResolveReverts(items)
	want = []bool{true, false, false}
	if !slices.Equal(got, want) {
		t.Errorf("revert in/out of range = %v, want %v", got, want)
	}

	// Reverting a merge commit also hides commits brought in by the merged branch.
	items = []changelog.Revertible{
		{SHA: "4444444", Parents: []string{"3333333"}, Header: `Revert "Merge PR #5"`, Reverts: &commit.Revert{SHA: "3333333"}},
		{SHA: "3333333", Parents: []string{"1111111", "2222222"}, Header: "Merge PR #5"},
		{SHA: "2222222", Parents: []string{"1111111"}, Header: "feat: branch work"},
		{SHA: "1111111", Header: "feat: mainline"},
	}
	got = changelog.ResolveReverts(items)
	want = []bool{false, false, false, true}
	if !slices.Equal(got, want) {
		t.Errorf("merge revert = %v, want %v", got, want)
	}
}

func TestRender(t *testing.T) {
	repo := github.Repo{Owner: "acme", Name: "app"}
	date := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)

	c1, _ := commit.Parse("feat(cli)!: support `<tag>` and #5 by @alice (#12)\n\nBREAKING CHANGE: drop old flag\n\nCloses #5, #8")
	c2, _ := commit.Parse("fix: handle `@scope/pkg` and `foo#9` safely (#11)")
	c3, _ := commit.Parse("chore: ignored unless breaking")

	rel := changelog.Release{
		Repo:        repo,
		Version:     "2.0.0",
		Tag:         "v2.0.0",
		PreviousTag: "v1.4.0",
		Date:        date,
		Entries: []changelog.Entry{
			{Commit: c2, SHA: "bbbbbbb111111111111111111111111111111111"},
			{Commit: c1, SHA: "aaaaaaa111111111111111111111111111111111"},
			{Commit: c3, SHA: "ccccccc111111111111111111111111111111111"},
		},
	}

	got := changelog.Render(rel, changelog.DefaultOptions())
	want := strings.Join([]string{
		"## [2.0.0](https://github.com/acme/app/compare/v1.4.0...v2.0.0) (2026-06-15)",
		"",
		"### ⚠ BREAKING CHANGES",
		"",
		"- **cli:** drop old flag ([#12](https://github.com/acme/app/issues/12)) ([aaaaaaa](https://github.com/acme/app/commit/aaaaaaa111111111111111111111111111111111))",
		"",
		"### Features",
		"",
		"- **cli:** support `<tag>` and [#5](https://github.com/acme/app/issues/5) by [@alice](https://github.com/alice) ([#12](https://github.com/acme/app/issues/12)) ([aaaaaaa](https://github.com/acme/app/commit/aaaaaaa111111111111111111111111111111111)), closes [#8](https://github.com/acme/app/issues/8)",
		"",
		"### Bug Fixes",
		"",
		"- handle `@scope/pkg` and `foo#9` safely ([#11](https://github.com/acme/app/issues/11)) ([bbbbbbb](https://github.com/acme/app/commit/bbbbbbb111111111111111111111111111111111))",
		"",
	}, "\n")

	if got != want {
		t.Errorf("Render mismatch:\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

func TestSpliceAndExtract(t *testing.T) {
	rc := changelog.Section{
		Version:  "1.1.0-rc.0",
		Markdown: "## 1.1.0-rc.0 (2026-05-01)\n\n### Features\n\n- preview\n",
	}
	stable := changelog.Section{
		Version:  "1.1.0",
		Markdown: "## 1.1.0 (2026-05-10)\n\n### Bug Fixes\n\n- polish\n",
	}
	v1 := changelog.Section{
		Version:  "1.0.0",
		Markdown: "## 1.0.0 (2026-04-01)\n\n### Features\n\n- init\n",
	}

	doc := changelog.Splice("", []changelog.Section{v1, rc})
	if newest, ok := changelog.Newest(doc); !ok || newest != "1.1.0-rc.0" {
		t.Fatalf("Newest = %q, %v; want 1.1.0-rc.0", newest, ok)
	}

	// Splicing 1.1.0 nests 1.1.0-rc.0 under it (depth 3).
	doc = changelog.Splice(doc, []changelog.Section{stable})
	if !strings.Contains(doc, "### 1.1.0-rc.0 (2026-05-01)\n\n#### Features") {
		t.Errorf("expected rc nested under stable:\n%s", doc)
	}
	if newest, ok := changelog.Newest(doc); !ok || newest != "1.1.0" {
		t.Fatalf("Newest after stable = %q, %v; want 1.1.0", newest, ok)
	}

	notes, ok := changelog.Notes(doc, "1.1.0")
	if !ok || !strings.Contains(notes, "1.1.0-rc.0") {
		t.Errorf("Notes(1.1.0) missing rc:\n%s", notes)
	}

	// Removing 1.1.0 promotes 1.1.0-rc.0 back to depth 2.
	removed := changelog.Remove(doc, "1.1.0")
	if !strings.Contains(removed, "## 1.1.0-rc.0 (2026-05-01)\n\n### Features") {
		t.Errorf("expected rc promoted back to depth 2:\n%s", removed)
	}

	again := changelog.Splice(doc, []changelog.Section{stable})
	if again != doc {
		t.Errorf("re-splice not idempotent:\n--- got ---\n%s\n--- want ---\n%s", again, doc)
	}
}

func TestRenderEdgeCases(t *testing.T) {
	repo := github.Repo{Owner: "acme", Name: "app"}
	date := time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC)

	// Unlisted breaking commit keeps PR + commit links, unwraps soft line breaks,
	// closes unclosed fences, shortens GitHub URLs, and handles scoped ordered lists.
	cUnlisted, _ := commit.Parse("chore!: drop node 18 (#789)\n\nBREAKING CHANGE: Drop Node 18\nand require Node 20.\nSee https://github.com/acme/app/issues/4 and https://github.com/other/repo/pull/9#issuecomment-123 and https://github.com/acme/app/commit/abcdef1234567890.")
	cList, _ := commit.Parse("refactor(api)!: change steps\n\nBREAKING CHANGE: 2. second step\n3. third step\n\n```js\nfoo()")
	cSubject, _ := commit.Parse("fix: <div><!-- hi --> #1 Wow!#12")
	cHeading, _ := commit.Parse("fix: # not a heading")
	cTask, _ := commit.Parse("fix: [ ] not a task")
	cOrdered, _ := commit.Parse("fix: 1. not a list")
	cCodeURL, _ := commit.Parse("fix: keep `https://github.com/acme/app/issues/4` and [fix for #99](https://example.com) and #0 and foo#123, shorten https://github.com/acme/app/issues/4")

	rel := changelog.Release{
		Repo: repo, Version: "3.0.0", Tag: "v3.0.0", Date: date,
		Entries: []changelog.Entry{
			{Commit: cUnlisted, SHA: "1111111aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
			{Commit: cList, SHA: "2222222bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
			{Commit: cSubject, SHA: "3333333ccccccccccccccccccccccccccccccccc"},
			{Commit: cHeading, SHA: "4444444ddddddddddddddddddddddddddddddddd"},
			{Commit: cTask, SHA: "5555555eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"},
			{Commit: cOrdered, SHA: "6666666fffffffffffffffffffffffffffffffff"},
			{Commit: cCodeURL, SHA: "7777777000000000000000000000000000000000"},
		},
		Dependencies: []string{"Updated dependency **core** to 2.0.0"},
	}

	got := changelog.Render(rel, changelog.DefaultOptions())
	checks := []string{
		"Drop Node 18 and require Node 20.",
		"[#4](https://github.com/acme/app/issues/4)",
		"[other/repo#9 (comment)](https://github.com/other/repo/pull/9#issuecomment-123)",
		"[abcdef1](https://github.com/acme/app/commit/abcdef1234567890)",
		"([#789](https://github.com/acme/app/issues/789)) ([1111111](https://github.com/acme/app/commit/1111111aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa))",
		"- **api:**\n\n  2. second step\n  3. third step\n\n  ```js\n  foo()\n  ```",
		`\<div\>\<!-- hi --\>`,
		`Wow\![#12](https://github.com/acme/app/issues/12)`,
		`- \# not a heading`,
		`- \[ ] not a task`,
		`- 1\. not a list`,
		"keep `https://github.com/acme/app/issues/4` and [fix for #99](https://example.com) and #0 and foo#123, shorten [#4](https://github.com/acme/app/issues/4)",
		"### Dependencies\n\n- Updated dependency **core** to 2.0.0",
	}
	for _, want := range checks {
		if !strings.Contains(got, want) {
			t.Errorf("Render missing %q in:\n%s", want, got)
		}
	}
}

func TestSplicePreservesOldPreReleaseHeadingsAndEdits(t *testing.T) {
	// Historical changelog with # 1.0.0-rc.45 + ### Bug Fixes must not be rewritten.
	existing := strings.Join([]string{
		"# Changelog",
		"",
		"## 1.0.0 (2025-01-01)",
		"",
		"### Features",
		"",
		"- launch",
		"",
		"# 1.0.0-rc.45 (2024-12-20)",
		"",
		"### Bug Fixes",
		"",
		"- hand-edited rc note",
		"",
	}, "\n")

	next := changelog.Section{
		Version:  "1.1.0",
		Markdown: "## 1.1.0 (2026-01-01)\n\n### Features\n\n- new stuff\n",
	}
	out := changelog.Splice(existing, []changelog.Section{next})
	if !strings.Contains(out, "# 1.0.0-rc.45 (2024-12-20)\n\n### Bug Fixes\n\n- hand-edited rc note") {
		t.Errorf("historical pre-release headings were modified:\n%s", out)
	}

	// FilterExistingPrereleases keeps manual edits to published pre-releases.
	withRC := "## 2.0.0-alpha.1 (2026-01-01)\n\n- manual note\n"
	filtered := changelog.FilterExistingPrereleases(withRC, []changelog.Section{
		{Version: "2.0.0-alpha.1", Markdown: "## 2.0.0-alpha.1 (2026-01-01)\n\n- generated\n"},
		{Version: "2.0.0", Markdown: "## 2.0.0 (2026-02-01)\n\n- stable\n"},
	})
	if len(filtered) != 1 || filtered[0].Version != "2.0.0" {
		t.Fatalf("FilterExistingPrereleases = %+v, want only 2.0.0", filtered)
	}
}

func FuzzRenderAndSplice(f *testing.F) {
	f.Add("feat(cli)!: <div>Wow!#12\n\nBREAKING CHANGE: line 1\nline 2\n```go\nx")
	f.Add("fix: https://github.com/acme/app/issues/4 #1 @alice")
	f.Fuzz(func(_ *testing.T, msg string) {
		c, ok := commit.Parse(msg)
		if !ok {
			return
		}
		md := changelog.Render(changelog.Release{
			Repo:    github.Repo{Owner: "acme", Name: "app"},
			Version: "1.0.0",
			Tag:     "v1.0.0",
			Date:    time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
			Entries: []changelog.Entry{{Commit: c, SHA: "1234567890abcdef1234567890abcdef12345678"}},
		}, changelog.DefaultOptions())
		changelog.Splice("", []changelog.Section{{Version: "1.0.0", Markdown: md}})
	})
}
