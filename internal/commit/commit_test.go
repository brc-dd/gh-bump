package commit_test

import (
	"slices"
	"testing"

	"github.com/brc-dd/gh-bump/internal/commit"
)

func TestParseConventional(t *testing.T) {
	c, ok := commit.Parse("feat(api)!: drop v1 endpoints (#42)\n\nBREAKING CHANGE: remove /v1 routes\n\nCloses #10, acme/other#20\nRefs #30, abc1234")
	if !ok {
		t.Fatal("expected commit to parse")
	}
	if c.Type != "feat" || c.Scope != "api" || c.Subject != "drop v1 endpoints" || c.PR != 42 {
		t.Fatalf("unexpected header fields: %+v", c)
	}
	if !slices.Equal(c.Breaking, []string{"remove /v1 routes"}) {
		t.Errorf("Breaking = %v", c.Breaking)
	}
	wantRefs := []commit.Reference{{Number: 10}, {Repo: "acme/other", Number: 20}}
	if !slices.Equal(c.References, wantRefs) {
		t.Errorf("References = %+v, want %+v", c.References, wantRefs)
	}
	wantMentions := []commit.Reference{{Number: 30}, {SHA: "abc1234"}}
	if !slices.Equal(c.Mentions, wantMentions) {
		t.Errorf("Mentions = %+v, want %+v", c.Mentions, wantMentions)
	}
}

func TestParseEdgeCases(t *testing.T) {
	c, ok := commit.Parse("refactor(*): change signature!")
	if !ok || c.Scope != "" || c.IsBreaking() {
		t.Fatalf("unexpected parse for wildcard scope: %+v, %v", c, ok)
	}

	c, ok = commit.Parse("refactor!: change signature (#7)")
	if !ok || !slices.Equal(c.Breaking, []string{"change signature"}) || c.PR != 7 {
		t.Fatalf("unexpected bang parse: %+v, %v", c, ok)
	}

	c, ok = commit.Parse("chore: prepare v1\n\nRelease-As: v1.0.0")
	if !ok || c.ReleaseAs != "1.0.0" {
		t.Fatalf("ReleaseAs = %q, want 1.0.0", c.ReleaseAs)
	}

	msg := "feat: add docs\n\n<!-- Closes #99 -->\n```text\nBREAKING CHANGE: not real\nCloses #88\n```\nCloses #12"
	c, ok = commit.Parse(msg)
	if !ok {
		t.Fatal("expected parse")
	}
	if c.IsBreaking() {
		t.Errorf("expected non-breaking, got %v", c.Breaking)
	}
	if !slices.Equal(c.References, []commit.Reference{{Number: 12}}) {
		t.Errorf("References = %+v, want [#12]", c.References)
	}

	for _, raw := range []string{"", "   \n", "Merge branch 'main'", "feat:   "} {
		if _, ok := commit.Parse(raw); ok {
			t.Errorf("Parse(%q) = true, want false", raw)
		}
	}
}

func TestParseRevertsAndReapplies(t *testing.T) {
	c, ok := commit.Parse("Revert \"feat(ui): add dark mode (#15)\" (#16)\n\nThis reverts commit 1234567890abcdef.")
	if !ok {
		t.Fatal("expected revert to parse")
	}
	if c.Type != "revert" || c.Scope != "ui" || c.Subject != "add dark mode" || c.PR != 16 {
		t.Fatalf("unexpected revert: %+v", c)
	}
	if c.Reverts == nil || c.Reverts.Header != "feat(ui): add dark mode (#15)" || c.Reverts.SHA != "1234567890abcdef" {
		t.Fatalf("unexpected Reverts: %+v", c.Reverts)
	}

	c, ok = commit.Parse("Reapply \"feat(ui): add dark mode\" (#17)\n\nThis reverts commit deadbeef.")
	if !ok {
		t.Fatal("expected reapply to parse")
	}
	if c.Type != "feat" || c.Scope != "ui" || c.Subject != "add dark mode" || c.Reverts == nil {
		t.Fatalf("unexpected reapply: %+v", c)
	}
	if c.Reverts.Header != `Revert "feat(ui): add dark mode"` || c.Reverts.SHA != "deadbeef" {
		t.Fatalf("unexpected reapply Reverts: %+v", c.Reverts)
	}
}

func TestParseBodyEdgeCases(t *testing.T) {
	// 4-space indented code sample containing ``` must not swallow a following BREAKING-CHANGE footer.
	msg := "feat!: replace config\n\nBREAKING CHANGE: indented example:\n\n    ```yaml\n    mode: strict\n\nReviewed-by: Jane Doe\nBREAKING-CHANGE: binary renamed"
	c, ok := commit.Parse(msg)
	if !ok {
		t.Fatal("expected parse")
	}
	if len(c.Breaking) != 2 || c.Breaking[1] != "binary renamed" {
		t.Fatalf("Breaking = %#v, want 2 notes with second 'binary renamed'", c.Breaking)
	}

	// Closing reference on the same line after a multi-line HTML comment ends.
	msg = "fix: edge\n\n<!--\nFixes #9 -->, Fixes #10"
	c, ok = commit.Parse(msg)
	if !ok {
		t.Fatal("expected parse")
	}
	if !slices.Equal(c.References, []commit.Reference{{Number: 10}}) {
		t.Errorf("References = %+v, want [#10]", c.References)
	}
}

func FuzzParseCommit(f *testing.F) {
	for _, seed := range []string{
		"feat(api)!: drop v1 (#42)\n\nBREAKING CHANGE: gone\nCloses #1",
		"Revert \"feat: x\"\n\nThis reverts commit 1234567.",
		"fix: <!-- a\nb --> Closes #2\n```sh\nBREAKING CHANGE: no\n```",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(_ *testing.T, s string) {
		commit.Parse(s)
	})
}
