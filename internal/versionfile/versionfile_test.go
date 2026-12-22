package versionfile_test

import (
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/brc-dd/gh-bump/internal/versionfile"
)

func TestReplaceFormats(t *testing.T) {
	cases := []struct {
		name string
		spec versionfile.Spec
		in   string
		ver  string
		want string
	}{
		{
			name: "package.json preserves comments and formatting",
			spec: versionfile.Spec{Path: "deno.jsonc"},
			in:   "{\n  // header comment\n  \"name\": \"app\",\n  \"version\": \"1.0.0\",\n}\n",
			ver:  "1.2.0",
			want: "{\n  // header comment\n  \"name\": \"app\",\n  \"version\": \"1.2.0\",\n}\n",
		},
		{
			name: "package-lock.json updates both top-level and root package",
			spec: versionfile.Spec{Path: "package-lock.json"},
			in:   "{\n  \"name\": \"app\",\n  \"version\": \"1.0.0\",\n  \"packages\": {\n    \"\": {\n      \"version\": \"1.0.0\"\n    }\n  }\n}\n",
			ver:  "1.1.0",
			want: "{\n  \"name\": \"app\",\n  \"version\": \"1.1.0\",\n  \"packages\": {\n    \"\": {\n      \"version\": \"1.1.0\"\n    }\n  }\n}\n",
		},
		{
			name: "Cargo.toml package.version preserves comments",
			spec: versionfile.Spec{Path: "Cargo.toml"},
			in:   "[package]\nname = \"demo\"\n# current version\nversion = \"0.3.0\"\n\n[dependencies]\nserde = \"1.0\"\n",
			ver:  "0.4.0",
			want: "[package]\nname = \"demo\"\n# current version\nversion = \"0.4.0\"\n\n[dependencies]\nserde = \"1.0\"\n",
		},
		{
			name: "Cargo.toml workspace.package.version",
			spec: versionfile.Spec{Path: "Cargo.toml"},
			in:   "[workspace]\nmembers = [\"crates/*\"]\n\n[workspace.package]\nversion = '0.1.0'\n",
			ver:  "0.2.0",
			want: "[workspace]\nmembers = [\"crates/*\"]\n\n[workspace.package]\nversion = '0.2.0'\n",
		},
		{
			name: "pyproject.toml poetry fallback when dynamic",
			spec: versionfile.Spec{Path: "pyproject.toml"},
			in:   "[project]\nname = \"pkg\"\ndynamic = [\"version\"]\n\n[tool.poetry]\nversion = \"1.0.0\"\n",
			ver:  "1.0.1",
			want: "[project]\nname = \"pkg\"\ndynamic = [\"version\"]\n\n[tool.poetry]\nversion = \"1.0.1\"\n",
		},
		{
			name: "pubspec.yaml plain scalar preserves comments",
			spec: versionfile.Spec{Path: "pubspec.yaml"},
			in:   "name: app\n# release\nversion: 1.2.3\n",
			ver:  "2.0.0",
			want: "name: app\n# release\nversion: 2.0.0\n",
		},
		{
			name: "VERSION preserves leading v",
			spec: versionfile.Spec{Path: "VERSION"},
			in:   "v1.2.3\n",
			ver:  "1.3.0",
			want: "v1.3.0\n",
		},
		{
			name: "regex pattern",
			spec: versionfile.Spec{Path: "version.go", Pattern: `const Version = "(?P<version>[^"]+)"`},
			in:   "package app\n\nconst Version = \"0.1.0\"\n",
			ver:  "0.2.0",
			want: "package app\n\nconst Version = \"0.2.0\"\n",
		},
		{
			name: "inline annotation",
			spec: versionfile.Spec{Path: "version.go", Annotation: true},
			in:   "package app\n\nconst Version = \"0.1.0\" // x-gh-bump-version\nconst Other = \"9.9.9\"\n",
			ver:  "1.0.0-rc.1",
			want: "package app\n\nconst Version = \"1.0.0-rc.1\" // x-gh-bump-version\nconst Other = \"9.9.9\"\n",
		},
		{
			name: "inline annotation with v prefix",
			spec: versionfile.Spec{Path: "action.yml", Annotation: true},
			in:   "DEFAULT_VERSION=\"v0.1.3\" # x-gh-bump-version\n",
			ver:  "0.2.0",
			want: "DEFAULT_VERSION=\"v0.2.0\" # x-gh-bump-version\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := versionfile.Replace(tc.spec, []byte(tc.in), tc.ver)
			if err != nil {
				t.Fatalf("Replace error: %v", err)
			}
			if string(got) != tc.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, tc.want)
			}
			readBack, err := versionfile.Read(tc.spec, got)
			if err != nil || readBack != tc.ver {
				t.Errorf("Read = %q, %v; want %q", readBack, err, tc.ver)
			}
		})
	}
}

func TestDetect(t *testing.T) {
	fsys := fstest.MapFS{
		"package.json":      {Data: []byte(`{"name":"a","version":"1.0.0"}`)},
		"package-lock.json": {Data: []byte(`{"name":"a","version":"1.0.0"}`)},
		"Cargo.toml":        {Data: []byte("[package]\nname = \"a\"\nversion.workspace = true\n")},
		"pyproject.toml":    {Data: []byte("[project]\nname = \"a\"\ndynamic = [\"version\"]\n")},
		"composer.json":     {Data: []byte(`{"name":"a/b"}`)},
		"README.md":         {Data: []byte("# hi")},
	}
	specs, err := versionfile.Detect(fsys)
	if err != nil {
		t.Fatalf("Detect error: %v", err)
	}
	var paths []string
	for _, s := range specs {
		paths = append(paths, s.Path)
	}
	want := []string{"package-lock.json", "package.json"}
	if !slices.Equal(paths, want) {
		t.Errorf("Detect = %v, want %v", paths, want)
	}
}

func TestReplaceRejectsInconsistentValues(t *testing.T) {
	content := []byte(`{"version":"1.0.0","packages":{"":{"version":"2.0.0"}}}`)
	_, err := versionfile.Replace(versionfile.Spec{Path: "package-lock.json"}, content, "1.1.0")
	if err == nil || !strings.Contains(err.Error(), "inconsistent") {
		t.Errorf("expected inconsistent error, got %v", err)
	}
}

func TestReplaceRejectsAmbiguousFiles(t *testing.T) {
	cases := []struct {
		name string
		spec versionfile.Spec
		in   string
		want string
	}{
		{
			name: "duplicate JSON key",
			spec: versionfile.Spec{Path: "package.json"},
			in:   "{\n  \"version\": \"1.0.0\",\n  \"version\": \"1.0.0\"\n}\n",
			want: "duplicate key",
		},
		{
			name: "duplicate TOML key",
			spec: versionfile.Spec{Path: "Cargo.toml"},
			in:   "[package]\nversion = \"1.0.0\"\nversion = \"1.0.0\"\n",
			want: "duplicate key",
		},
		{
			name: "duplicate YAML key",
			spec: versionfile.Spec{Path: "pubspec.yaml"},
			in:   "version: 1.0.0\nversion: 1.0.0\n",
			want: "duplicate key",
		},
		{
			name: "multi-document YAML",
			spec: versionfile.Spec{Path: "Chart.yaml"},
			in:   "version: 1.0.0\n---\nversion: 2.0.0\n",
			want: "multiple YAML documents",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := versionfile.Replace(tc.spec, []byte(tc.in), "1.2.0")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Replace error = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func FuzzReplace(f *testing.F) {
	f.Add("package.json", `{"version":"1.0.0"}`)
	f.Add("Cargo.toml", "[package]\nversion = \"1.0.0\"\n")
	f.Add("pubspec.yaml", "version: 1.0.0\n")
	f.Fuzz(func(_ *testing.T, path, content string) {
		switch path {
		case "package.json", "Cargo.toml", "pubspec.yaml":
			_, _ = versionfile.Replace(versionfile.Spec{Path: path}, []byte(content), "2.0.0")
		}
	})
}
