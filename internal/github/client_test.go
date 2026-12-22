package github_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/brc-dd/gh-bump/internal/github"
)

type rewriteTransport struct {
	target *url.URL
	base   http.RoundTripper
}

func (rt rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.URL.Scheme = rt.target.Scheme
	clone.URL.Host = rt.target.Host
	return rt.base.RoundTrip(clone)
}

func newTestClient(t *testing.T, handler http.HandlerFunc) *github.Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	c, err := github.NewClient(github.Repo{Owner: "acme", Name: "app"}, github.Options{
		Token:     "test-token",
		Transport: rewriteTransport{target: u, base: srv.Client().Transport},
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	return c
}

func TestRepoURLs(t *testing.T) {
	r := github.Repo{Owner: "acme", Name: "app"}
	if got := r.CompareURL("pkg/v1.0.0", "pkg/v1.1.0"); got != "https://github.com/acme/app/compare/pkg/v1.0.0...pkg/v1.1.0" {
		t.Errorf("CompareURL = %q", got)
	}
	if got := r.UserURL("dependabot[bot]"); got != "https://github.com/apps/dependabot" {
		t.Errorf("UserURL bot = %q", got)
	}
}

func TestClientRESTAndGraphQL(t *testing.T) {
	sha := strings.Repeat("a", 40)
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "POST" && r.URL.Path == "/graphql":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"repository": map[string]any{
						"c0": map[string]any{
							"oid": sha,
							"authors": map[string]any{
								"nodes": []map[string]any{{"name": "Alice", "email": "a@x.dev", "user": map[string]any{"login": "alice"}}},
							},
							"associatedPullRequests": map[string]any{
								"nodes": []map[string]any{{
									"number":      7,
									"merged":      true,
									"mergeCommit": map[string]any{"oid": sha},
									"repository":  map[string]any{"nameWithOwner": "acme/app"},
									"author":      map[string]any{"__typename": "User", "login": "alice"},
									"closingIssuesReferences": map[string]any{
										"nodes": []map[string]any{{"number": 42, "repository": map[string]any{"nameWithOwner": "acme/app"}}},
									},
								}},
							},
						},
					},
				},
			})
		case r.Method == "GET" && r.URL.Path == "/repos/acme/app/git/ref/heads/main":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"object": map[string]any{"sha": sha, "type": "commit"},
			})
		case r.Method == "POST" && r.URL.Path == "/repos/acme/app/git/tags":
			_ = json.NewEncoder(w).Encode(map[string]any{"sha": strings.Repeat("b", 40)})
		case r.Method == "GET" && r.URL.Path == "/repos/acme/app/actions/workflows/test.yaml/runs":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"workflow_runs": []map[string]any{{
					"id": 101, "status": "completed", "conclusion": "success", "event": "push",
					"html_url": "https://github.com/acme/app/actions/runs/101",
				}},
			})
		case r.Method == "GET" && r.URL.Path == "/repos/acme/app/releases/tags/v1.0.0":
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "Not Found"})
		case r.Method == "GET" && r.URL.Path == "/repos/acme/app/releases":
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"id": 99, "tag_name": "untagged-abc123", "name": "v1.0.0", "draft": true, "html_url": "https://github.com/acme/app/releases/tag/untagged-abc123",
			}})
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})

	ctx := context.Background()
	commits, err := c.Commits(ctx, []string{sha})
	if err != nil {
		t.Fatalf("Commits: %v", err)
	}
	if len(commits[sha].PullRequests) != 1 || commits[sha].PullRequests[0].Number != 7 {
		t.Fatalf("unexpected commit metadata: %+v", commits[sha])
	}

	gotSHA, found, err := c.Ref(ctx, "heads/main")
	if err != nil || !found || gotSHA != sha {
		t.Fatalf("Ref = %q, %v, %v", gotSHA, found, err)
	}

	rel, err := c.ReleaseByTag(ctx, "v1.0.0")
	if err != nil || rel == nil || rel.ID != 99 || !rel.Draft {
		t.Fatalf("ReleaseByTag draft = %+v, %v", rel, err)
	}

	tagSHA, err := c.CreateTag(ctx, "v1.0.0", "v1.0.0", sha)
	if err != nil || tagSHA != strings.Repeat("b", 40) {
		t.Fatalf("CreateTag = %q, %v", tagSHA, err)
	}

	runs, err := c.WorkflowRuns(ctx, "test.yaml", sha)
	if err != nil || len(runs) != 1 || runs[0].ID != 101 || runs[0].Conclusion != "success" {
		t.Fatalf("WorkflowRuns = %+v, %v", runs, err)
	}
}
