package version_test

import (
	"slices"
	"testing"

	"github.com/brc-dd/gh-bump/internal/version"
)

func TestParseAndCompare(t *testing.T) {
	valid := []string{
		"0.0.0",
		"0.1.0",
		"1.2.3",
		"1.2.3-alpha",
		"1.2.3-alpha.1",
		"1.2.3-0.3.7",
		"1.2.3-x.7.z.92",
		"1.2.3+20130313144700",
		"1.2.3-beta+exp.sha.5114f85",
	}
	for _, s := range valid {
		v, err := version.Parse(s)
		if err != nil {
			t.Errorf("Parse(%q) unexpected error: %v", s, err)
			continue
		}
		if got := v.String(); got != s {
			t.Errorf("Parse(%q).String() = %q", s, got)
		}
	}

	invalid := []string{
		"", "v1.2.3", "1", "1.2", "1.2.3.4",
		"01.2.3", "1.02.3", "1.2.03",
		"1.2.3-", "1.2.3+", "1.2.3-01", "1.2.3-alpha..1", "1.2.3-alpha_1", "1.2.3+a!",
	}
	for _, s := range invalid {
		if v, err := version.Parse(s); err == nil {
			t.Errorf("Parse(%q) = %v, want error", s, v)
		}
	}

	// SemVer 2.0.0 precedence order.
	ordered := []string{
		"1.0.0-alpha",
		"1.0.0-alpha.1",
		"1.0.0-alpha.beta",
		"1.0.0-beta",
		"1.0.0-beta.2",
		"1.0.0-beta.11",
		"1.0.0-rc.1",
		"1.0.0",
		"1.0.1",
		"1.1.0",
		"2.0.0",
	}
	for i := range len(ordered) - 1 {
		a, b := version.MustParse(ordered[i]), version.MustParse(ordered[i+1])
		if a.Compare(b) >= 0 {
			t.Errorf("%s should be < %s", a, b)
		}
		if b.Compare(a) <= 0 {
			t.Errorf("%s should be > %s", b, a)
		}
	}
	if version.MustParse("1.0.0+a").Compare(version.MustParse("1.0.0+b")) != 0 {
		t.Error("build metadata must not affect precedence")
	}
}

func TestTags(t *testing.T) {
	cases := []struct {
		in     string
		ok     bool
		prefix string
		ver    string
	}{
		{"v1.2.3", true, "v", "1.2.3"},
		{"1.2.3", true, "", "1.2.3"},
		{"@acme/core@2.0.0-rc.1", true, "@acme/core@", "2.0.0-rc.1"},
		{"tools/v0.4.0", true, "tools/v", "0.4.0"},
		{"v1", false, "", ""},
		{"v1.2", false, "", ""},
		{"v1.2.3.4", false, "", ""},
		{"latest", false, "", ""},
	}
	for _, tc := range cases {
		got, ok := version.ParseTag(tc.in)
		if ok != tc.ok {
			t.Errorf("ParseTag(%q) ok = %v, want %v", tc.in, ok, tc.ok)
			continue
		}
		if ok && (got.Prefix != tc.prefix || got.Version.String() != tc.ver) {
			t.Errorf("ParseTag(%q) = {%q, %s}, want {%q, %s}", tc.in, got.Prefix, got.Version, tc.prefix, tc.ver)
		}
	}

	if got := version.DetectPrefix(nil); got != "v" {
		t.Errorf("DetectPrefix(nil) = %q, want v", got)
	}
	if got := version.DetectPrefix([]string{"1.0.0", "1.1.0", "core@9.0.0"}); got != "" {
		t.Errorf("DetectPrefix bare = %q, want empty", got)
	}
	if got := version.DetectPrefix([]string{"1.0.0", "v1.0.0"}); got != "v" {
		t.Errorf("DetectPrefix tie = %q, want v", got)
	}

	tags := []string{"v1.0.0", "v1.1.0-rc.1", "v1.1.0-rc.2", "v1.1.0", "v2.0.0-beta.0", "core@3.0.0", "v1"}
	if got, ok := version.LatestTag(tags, "v", true, nil); !ok || got != "v1.1.0" {
		t.Errorf("LatestTag stable = %q, %v; want v1.1.0", got, ok)
	}
	if got, ok := version.LatestTag(tags, "v", false, nil); !ok || got != "v2.0.0-beta.0" {
		t.Errorf("LatestTag all = %q, %v; want v2.0.0-beta.0", got, ok)
	}

	lo, hi := version.MustParse("1.0.0"), version.MustParse("1.1.0")
	gotRange := version.TagsInRange(tags, "v", &lo, &hi)
	wantRange := []string{"v1.1.0-rc.1", "v1.1.0-rc.2"}
	if !slices.Equal(gotRange, wantRange) {
		t.Errorf("TagsInRange = %v, want %v", gotRange, wantRange)
	}
}

func TestBumpAndPrerelease(t *testing.T) {
	defaultRules := version.Rules{}
	strictRules := version.Rules{PreMajorBreaking: version.Major, PreMajorFeature: version.Patch}

	cases := []struct {
		rules version.Rules
		cur   string
		lvl   version.Level
		want  string
	}{
		{defaultRules, "1.2.3", version.Patch, "1.2.4"},
		{defaultRules, "1.2.3", version.Minor, "1.3.0"},
		{defaultRules, "1.2.3", version.Major, "2.0.0"},
		{defaultRules, "0.2.3", version.Major, "0.3.0"},
		{defaultRules, "0.2.3", version.Minor, "0.3.0"},
		{strictRules, "0.2.3", version.Major, "1.0.0"},
		{strictRules, "0.2.3", version.Minor, "0.2.4"},
		{defaultRules, "1.2.3-rc.1+b1", version.Patch, "1.2.4"},
	}
	for _, tc := range cases {
		got := tc.rules.Next(version.MustParse(tc.cur), tc.lvl).String()
		if got != tc.want {
			t.Errorf("Next(%s, %s) = %s, want %s", tc.cur, tc.lvl, got, tc.want)
		}
	}

	existing := []version.Version{
		version.MustParse("2.0.0-rc.0"),
		version.MustParse("2.0.0-rc.2"),
		version.MustParse("2.0.0-beta.5"),
	}
	if got := version.NextPrerelease(version.MustParse("2.0.0"), "rc", existing).String(); got != "2.0.0-rc.3" {
		t.Errorf("NextPrerelease rc = %s, want 2.0.0-rc.3", got)
	}
	if got := version.NextPrerelease(version.MustParse("2.0.0"), "alpha", existing).String(); got != "2.0.0-alpha.0" {
		t.Errorf("NextPrerelease alpha = %s, want 2.0.0-alpha.0", got)
	}
	numericExisting := []version.Version{version.MustParse("0.27.0-0"), version.MustParse("0.27.0-2")}
	if got := version.NextPrerelease(version.MustParse("0.27.0"), "", numericExisting).String(); got != "0.27.0-3" {
		t.Errorf("NextPrerelease numeric = %s, want 0.27.0-3", got)
	}
	if got := version.NextPrerelease(version.MustParse("0.28.0"), "", nil).String(); got != "0.28.0-0" {
		t.Errorf("NextPrerelease numeric first = %s, want 0.28.0-0", got)
	}

	bumpCases := []struct {
		in      string
		wantStr string
		wantErr bool
	}{
		{"", "", false},
		{"patch", "patch", false},
		{"minor", "minor", false},
		{"major", "major", false},
		{"prepatch", "prepatch", false},
		{"preminor", "preminor", false},
		{"premajor", "premajor", false},
		{"prerelease", "prerelease", false},
		{"1.6.0", "1.6.0", false},
		{"v0.27.0-0", "0.27.0-0", false},
		{"2.0.0-rc.1", "2.0.0-rc.1", false},
		{"1.0.0+build", "", true},
		{"invalid", "", true},
	}
	for _, tc := range bumpCases {
		got, err := version.ParseBump(tc.in)
		if (err != nil) != tc.wantErr {
			t.Errorf("ParseBump(%q) err = %v, wantErr %v", tc.in, err, tc.wantErr)
			continue
		}
		if !tc.wantErr && got.String() != tc.wantStr {
			t.Errorf("ParseBump(%q).String() = %q, want %q", tc.in, got.String(), tc.wantStr)
		}
	}
}

func FuzzParseVersion(f *testing.F) {
	for _, seed := range []string{"0.1.0", "1.2.3-rc.0", "1.0.0-0", "1.0.0+build.1", "v1.2.3", ""} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, s string) {
		v, err := version.Parse(s)
		if err != nil {
			return
		}
		v2, err := version.Parse(v.String())
		if err != nil || v.Compare(v2) != 0 {
			t.Fatalf("round-trip failed for %q -> %q (%v)", s, v.String(), err)
		}
	})
}

func TestChannel(t *testing.T) {
	released := []version.Version{
		version.MustParse("1.0.0"),
		version.MustParse("1.2.0"),
		version.MustParse("2.0.0"),
		version.MustParse("3.0.0-rc.0"),
	}
	cases := []struct {
		v       string
		latest  bool
		channel string
	}{
		{"2.1.0", true, "latest"},
		{"2.0.0", true, "latest"},
		{"1.2.1", false, "latest-1"},
		{"1.0.1", false, "latest-1.0"},
		{"3.0.0-rc.1", false, "rc"},
		{"1.3.0-beta.0", false, "beta-1"},
		{"1.0.1-0", false, "prerelease-1.0"},
	}
	for _, tc := range cases {
		v := version.MustParse(tc.v)
		if got := version.IsLatest(v, released); got != tc.latest {
			t.Errorf("IsLatest(%s) = %v, want %v", tc.v, got, tc.latest)
		}
		if got := version.Channel(v, released); got != tc.channel {
			t.Errorf("Channel(%s) = %q, want %q", tc.v, got, tc.channel)
		}
	}
}
