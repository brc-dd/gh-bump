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
		"- **cli:** drop old flag",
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

	// Notes for 1.1.0 includes nested pre-release.
	notes, ok := changelog.Notes(doc, "1.1.0")
	if !ok || !strings.Contains(notes, "1.1.0-rc.0") {
		t.Errorf("Notes(1.1.0) missing rc:\n%s", notes)
	}

	// Removing 1.1.0 promotes 1.1.0-rc.0 back to depth 2.
	removed := changelog.Remove(doc, "1.1.0")
	if !strings.Contains(removed, "## 1.1.0-rc.0 (2026-05-01)\n\n### Features") {
		t.Errorf("expected rc promoted back to depth 2:\n%s", removed)
	}

	// Idempotent re-splice.
	again := changelog.Splice(doc, []changelog.Section{stable})
	if again != doc {
		t.Errorf("re-splice not idempotent:\n--- got ---\n%s\n--- want ---\n%s", again, doc)
	}
}
