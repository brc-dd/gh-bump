package github

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cli/go-gh/v2/pkg/api"
)

// ErrAlreadyExists is returned when creating a ref that already exists.
var ErrAlreadyExists = errors.New("already exists")

// Git tree file modes.
const (
	ModeFile       = "100644"
	ModeExecutable = "100755"
	ModeSymlink    = "120000"
)

// Author is a commit author or co-author returned by GitHub.
type Author struct {
	Name  string
	Email string
	Login string
}

// IssueRef is an issue closed by a pull request.
type IssueRef struct {
	Number int
	URL    string
	Repo   string
}

// PullRequest is a GitHub pull request (used by both REST and GraphQL callers).
type PullRequest struct {
	Number      int
	URL         string
	Title       string
	Body        string
	State       string
	Draft       bool
	Merged      bool
	MergedAt    time.Time
	Author      string
	Labels      []string
	HeadRef     string
	HeadSHA     string
	BaseRef     string
	MergeCommit string
	Closes      []IssueRef
}

// Commit is the GitHub metadata associated with a git commit.
type Commit struct {
	Hash         string
	Authors      []Author
	PullRequests []PullRequest
}

// TreeEntry is one file mutation when creating a git tree. Empty SHA deletes Path.
type TreeEntry struct {
	Path string
	Mode string
	SHA  string
}

// NewPull describes a pull request to open.
type NewPull struct {
	Title string
	Body  string
	Head  string
	Base  string
	Draft bool
}

// PullUpdate modifies a pull request. Nil fields are left unchanged.
type PullUpdate struct {
	Title *string
	Body  *string
	State *string
}

// Release is a GitHub release.
type Release struct {
	ID         int64
	TagName    string
	Name       string
	Body       string
	URL        string
	Draft      bool
	Prerelease bool
	Target     string
}

// NewRelease describes a GitHub release to create.
type NewRelease struct {
	TagName            string
	Target             string
	Name               string
	Body               string
	Draft              bool
	Prerelease         bool
	MakeLatest         string
	DiscussionCategory string
}

// ReleaseUpdate modifies a GitHub release. Nil/empty fields are left unchanged.
type ReleaseUpdate struct {
	TagName    string
	Name       *string
	Body       *string
	Draft      *bool
	Prerelease *bool
	MakeLatest string
}

// WorkflowRun describes a GitHub Actions workflow run for a commit.
type WorkflowRun struct {
	ID         int64
	Status     string
	Conclusion string
	Event      string
	URL        string
	CreatedAt  time.Time
}

// Options configures NewClient. The zero value uses gh's stored credentials.
type Options struct {
	Token     string
	Transport http.RoundTripper
}

type graphQLClient interface {
	DoWithContext(ctx context.Context, query string, variables map[string]any, response any) error
}

type restClient interface {
	DoWithContext(ctx context.Context, method, path string, body io.Reader, response any) error
}

// Client talks to GitHub's GraphQL and REST APIs for a single repository.
type Client struct {
	gql         graphQLClient
	rest        restClient
	repo        Repo
	batchSize   int
	concurrency int
}

const (
	defaultBatchSize   = 50
	defaultConcurrency = 4
	minBatchSize       = 5
	maxTagPeelDepth    = 5
)

// NewClient constructs a GitHub API client for repo.
func NewClient(repo Repo, opts Options) (*Client, error) {
	apiOpts := api.ClientOptions{
		Host:      repo.host(),
		AuthToken: opts.Token,
		Transport: opts.Transport,
	}
	gql, err := api.NewGraphQLClient(apiOpts)
	if err != nil {
		return nil, err
	}
	rest, err := api.NewRESTClient(apiOpts)
	if err != nil {
		return nil, err
	}
	return &Client{
		gql:         gql,
		rest:        rest,
		repo:        repo,
		batchSize:   defaultBatchSize,
		concurrency: defaultConcurrency,
	}, nil
}

const commitFragment = `
fragment C on Commit {
  oid
  authors(first: 10) { nodes { name email user { login } } }
  associatedPullRequests(first: 5) {
    nodes {
      number title url merged mergedAt baseRefName
      repository { nameWithOwner }
      author { __typename login }
      mergeCommit { oid }
      closingIssuesReferences(first: 25) {
        nodes { number url repository { nameWithOwner } }
      }
    }
  }
}`

var fullHashRe = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// Commits fetches associated pull requests, closing issues, and authors for hashes.
func (c *Client) Commits(ctx context.Context, hashes []string) (map[string]Commit, error) {
	seen := make(map[string]bool, len(hashes))
	unique := make([]string, 0, len(hashes))
	for _, h := range hashes {
		if !fullHashRe.MatchString(h) {
			return nil, fmt.Errorf("github: %q is not a full commit hash", h)
		}
		if !seen[h] {
			seen[h] = true
			unique = append(unique, h)
		}
	}

	var (
		mu      sync.Mutex
		wg      sync.WaitGroup
		errs    []error
		results = make(map[string]Commit, len(unique))
		sem     = make(chan struct{}, c.concurrency)
	)
	for start := 0; start < len(unique); start += c.batchSize {
		batch := unique[start:min(start+c.batchSize, len(unique))]
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()

			found, err := c.fetchBatch(ctx, batch)
			mu.Lock()
			defer mu.Unlock()
			maps.Copy(results, found)
			if err != nil {
				errs = append(errs, err)
			}
		})
	}
	wg.Wait()

	if err := ctx.Err(); err != nil {
		return results, err
	}
	return results, errors.Join(errs...)
}

func (c *Client) fetchBatch(ctx context.Context, hashes []string) (map[string]Commit, error) {
	found, err := c.queryCommits(ctx, hashes)
	if err == nil || len(hashes) <= minBatchSize || ctx.Err() != nil || !isTransient(err) {
		return found, err
	}
	mid := len(hashes) / 2
	left, lErr := c.fetchBatch(ctx, hashes[:mid])
	right, rErr := c.fetchBatch(ctx, hashes[mid:])
	maps.Copy(left, right)
	return left, errors.Join(lErr, rErr)
}

func isTransient(err error) bool {
	var httpErr *api.HTTPError
	if errors.As(err, &httpErr) {
		return httpErr.StatusCode >= 500
	}
	var gqlErr *api.GraphQLError
	if errors.As(err, &gqlErr) {
		for _, e := range gqlErr.Errors {
			if e.Type != "" {
				return false
			}
		}
		return true
	}
	return false
}

func (c *Client) queryCommits(ctx context.Context, hashes []string) (map[string]Commit, error) {
	var q strings.Builder
	q.WriteString("query($owner:String!,$name:String!){repository(owner:$owner,name:$name){")
	for i, h := range hashes {
		fmt.Fprintf(&q, "c%d:object(oid:%q){...C} ", i, h)
	}
	q.WriteString("}}")
	q.WriteString(commitFragment)

	var resp struct {
		Repository map[string]*gqlCommitNode
	}
	err := c.gql.DoWithContext(ctx, q.String(), map[string]any{
		"owner": c.repo.Owner,
		"name":  c.repo.Name,
	}, &resp)

	found := make(map[string]Commit, len(hashes))
	for i, h := range hashes {
		if node := resp.Repository[fmt.Sprintf("c%d", i)]; node != nil && node.OID != "" {
			found[h] = node.toCommit(h, c.repo)
		}
	}
	if err != nil {
		return found, fmt.Errorf("github: query %d commits in %s: %w", len(hashes), c.repo.NameWithOwner(), err)
	}
	return found, nil
}

type gqlCommitNode struct {
	OID     string `json:"oid"`
	Authors struct {
		Nodes []struct {
			Name  string `json:"name"`
			Email string `json:"email"`
			User  *struct {
				Login string `json:"login"`
			} `json:"user"`
		} `json:"nodes"`
	} `json:"authors"`
	AssociatedPullRequests struct {
		Nodes []struct {
			Number      int        `json:"number"`
			Title       string     `json:"title"`
			URL         string     `json:"url"`
			Merged      bool       `json:"merged"`
			MergedAt    *time.Time `json:"mergedAt"`
			BaseRefName string     `json:"baseRefName"`
			Repository  struct {
				NameWithOwner string `json:"nameWithOwner"`
			} `json:"repository"`
			Author *struct {
				Typename string `json:"__typename"`
				Login    string `json:"login"`
			} `json:"author"`
			MergeCommit *struct {
				OID string `json:"oid"`
			} `json:"mergeCommit"`
			ClosingIssuesReferences struct {
				Nodes []struct {
					Number     int    `json:"number"`
					URL        string `json:"url"`
					Repository struct {
						NameWithOwner string `json:"nameWithOwner"`
					} `json:"repository"`
				} `json:"nodes"`
			} `json:"closingIssuesReferences"`
		} `json:"nodes"`
	} `json:"associatedPullRequests"`
}

func (n *gqlCommitNode) toCommit(hash string, repo Repo) Commit {
	out := Commit{Hash: hash}
	for _, a := range n.Authors.Nodes {
		author := Author{Name: a.Name, Email: a.Email}
		if a.User != nil {
			author.Login = a.User.Login
		}
		out.Authors = append(out.Authors, author)
	}
	for _, p := range n.AssociatedPullRequests.Nodes {
		if !strings.EqualFold(p.Repository.NameWithOwner, repo.NameWithOwner()) {
			continue
		}
		pr := PullRequest{
			Number:  p.Number,
			Title:   p.Title,
			URL:     p.URL,
			Merged:  p.Merged,
			BaseRef: p.BaseRefName,
		}
		if p.Author != nil {
			pr.Author = p.Author.Login
			if p.Author.Typename == "Bot" && !strings.HasSuffix(pr.Author, "[bot]") {
				pr.Author += "[bot]"
			}
		}
		if p.MergedAt != nil {
			pr.MergedAt = *p.MergedAt
		}
		if p.MergeCommit != nil {
			pr.MergeCommit = p.MergeCommit.OID
		}
		for _, issue := range p.ClosingIssuesReferences.Nodes {
			pr.Closes = append(pr.Closes, IssueRef{
				Number: issue.Number,
				URL:    issue.URL,
				Repo:   issue.Repository.NameWithOwner,
			})
		}
		out.PullRequests = append(out.PullRequests, pr)
	}
	return out
}

func (c *Client) repoPath(parts ...string) string {
	return "repos/" + url.PathEscape(c.repo.Owner) + "/" + url.PathEscape(c.repo.Name) + "/" + strings.Join(parts, "/")
}

func (c *Client) send(ctx context.Context, method, path string, body, out any) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(b)
	}
	return c.rest.DoWithContext(ctx, method, path, r, out)
}

func isHTTPStatus(err error, code int) bool {
	var httpErr *api.HTTPError
	return errors.As(err, &httpErr) && httpErr.StatusCode == code
}

// Ref returns the commit SHA for ref (without "refs/", e.g. "heads/main" or
// "tags/v1.0.0"), peeling annotated tag objects.
func (c *Client) Ref(ctx context.Context, ref string) (string, bool, error) {
	type gitObj struct {
		Object struct {
			SHA  string `json:"sha"`
			Type string `json:"type"`
		} `json:"object"`
	}
	var obj gitObj
	err := c.rest.DoWithContext(ctx, "GET", c.repoPath("git", "ref", escapeRef(ref)), nil, &obj)
	if isHTTPStatus(err, 404) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("github: get ref %s: %w", ref, err)
	}
	for range maxTagPeelDepth {
		if obj.Object.Type != "tag" {
			return obj.Object.SHA, true, nil
		}
		tagSHA := obj.Object.SHA
		obj = gitObj{}
		if err := c.rest.DoWithContext(ctx, "GET", c.repoPath("git", "tags", url.PathEscape(tagSHA)), nil, &obj); err != nil {
			return "", false, fmt.Errorf("github: peel tag %s: %w", ref, err)
		}
	}
	if obj.Object.Type != "tag" {
		return obj.Object.SHA, true, nil
	}
	return "", false, fmt.Errorf("github: ref %s has nested tag depth > %d", ref, maxTagPeelDepth)
}

// CreateTag creates an annotated git tag object pointing to object and returns its SHA.
func (c *Client) CreateTag(ctx context.Context, tag, message, object string) (string, error) {
	var resp struct {
		SHA string `json:"sha"`
	}
	err := c.send(ctx, "POST", c.repoPath("git", "tags"), map[string]string{
		"tag":     tag,
		"message": message,
		"object":  object,
		"type":    "commit",
	}, &resp)
	if err != nil {
		return "", fmt.Errorf("github: create tag %s: %w", tag, err)
	}
	return resp.SHA, nil
}

// CreateRef creates refs/<ref> pointing to sha.
func (c *Client) CreateRef(ctx context.Context, ref, sha string) error {
	err := c.send(ctx, "POST", c.repoPath("git", "refs"), map[string]string{
		"ref": "refs/" + ref,
		"sha": sha,
	}, nil)
	if err == nil {
		return nil
	}
	var httpErr *api.HTTPError
	if errors.As(err, &httpErr) && httpErr.StatusCode == 422 && strings.Contains(strings.ToLower(httpErr.Message), "already exists") {
		return fmt.Errorf("%w: %s", ErrAlreadyExists, ref)
	}
	return fmt.Errorf("github: create ref %s: %w", ref, err)
}

// UpdateRef moves refs/<ref> to sha.
func (c *Client) UpdateRef(ctx context.Context, ref, sha string, force bool) error {
	if err := c.send(ctx, "PATCH", c.repoPath("git", "refs", escapeRef(ref)), map[string]any{
		"sha":   sha,
		"force": force,
	}, nil); err != nil {
		return fmt.Errorf("github: update ref %s: %w", ref, err)
	}
	return nil
}

// CreateBlob uploads raw content and returns its blob SHA.
func (c *Client) CreateBlob(ctx context.Context, content []byte) (string, error) {
	var resp struct {
		SHA string `json:"sha"`
	}
	err := c.send(ctx, "POST", c.repoPath("git", "blobs"), map[string]string{
		"content":  base64.StdEncoding.EncodeToString(content),
		"encoding": "base64",
	}, &resp)
	if err != nil {
		return "", fmt.Errorf("github: create blob: %w", err)
	}
	return resp.SHA, nil
}

// CreateTree builds a new git tree over baseTree and returns its SHA.
func (c *Client) CreateTree(ctx context.Context, baseTree string, entries []TreeEntry) (string, error) {
	type apiEntry struct {
		Path string  `json:"path"`
		Mode string  `json:"mode"`
		Type string  `json:"type"`
		SHA  *string `json:"sha"`
	}
	items := make([]apiEntry, 0, len(entries))
	for _, e := range entries {
		if e.Path == "" {
			return "", errors.New("github: tree entry has empty path")
		}
		item := apiEntry{Path: e.Path, Mode: e.Mode, Type: "blob"}
		if e.SHA != "" {
			sha := e.SHA
			item.SHA = &sha
		}
		items = append(items, item)
	}
	var resp struct {
		SHA string `json:"sha"`
	}
	err := c.send(ctx, "POST", c.repoPath("git", "trees"), struct {
		BaseTree string     `json:"base_tree,omitempty"`
		Tree     []apiEntry `json:"tree"`
	}{baseTree, items}, &resp)
	if err != nil {
		return "", fmt.Errorf("github: create tree: %w", err)
	}
	return resp.SHA, nil
}

// CreateCommit creates a commit pointing to tree with parents and returns its SHA.
func (c *Client) CreateCommit(ctx context.Context, message, tree string, parents []string) (string, error) {
	if parents == nil {
		parents = []string{}
	}
	var resp struct {
		SHA string `json:"sha"`
	}
	err := c.send(ctx, "POST", c.repoPath("git", "commits"), map[string]any{
		"message": message,
		"tree":    tree,
		"parents": parents,
	}, &resp)
	if err != nil {
		return "", fmt.Errorf("github: create commit: %w", err)
	}
	return resp.SHA, nil
}

// Contains reports whether sha is part of branch on GitHub.
func (c *Client) Contains(ctx context.Context, branch, sha string) (bool, error) {
	var resp struct {
		Status string `json:"status"`
	}
	path := c.repoPath("compare", url.PathEscape(sha)+"..."+escapeRef(branch)) + "?per_page=1"
	err := c.rest.DoWithContext(ctx, "GET", path, nil, &resp)
	if isHTTPStatus(err, 404) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("github: compare %s with %s: %w", branch, sha, err)
	}
	return resp.Status == "ahead" || resp.Status == "identical", nil
}

// WorkflowRuns lists GitHub Actions runs of workflow (filename or ID) for headSHA.
func (c *Client) WorkflowRuns(ctx context.Context, workflow, headSHA string) ([]WorkflowRun, error) {
	q := url.Values{
		"head_sha": {headSHA},
		"per_page": {"100"},
	}
	var resp struct {
		WorkflowRuns []struct {
			ID         int64     `json:"id"`
			Status     string    `json:"status"`
			Conclusion string    `json:"conclusion"`
			Event      string    `json:"event"`
			HTMLURL    string    `json:"html_url"`
			CreatedAt  time.Time `json:"created_at"`
		} `json:"workflow_runs"`
	}
	path := c.repoPath("actions", "workflows", url.PathEscape(workflow), "runs") + "?" + q.Encode()
	err := c.rest.DoWithContext(ctx, "GET", path, nil, &resp)
	if isHTTPStatus(err, 404) {
		return nil, fmt.Errorf("github: workflow %q not found", workflow)
	}
	if isHTTPStatus(err, 403) {
		return nil, fmt.Errorf("github: list runs for %s: %w (ensure the workflow has 'actions: read' permission)", workflow, err)
	}
	if err != nil {
		return nil, fmt.Errorf("github: list runs for %s: %w", workflow, err)
	}
	out := make([]WorkflowRun, len(resp.WorkflowRuns))
	for i, r := range resp.WorkflowRuns {
		out[i] = WorkflowRun{
			ID:         r.ID,
			Status:     r.Status,
			Conclusion: r.Conclusion,
			Event:      r.Event,
			URL:        r.HTMLURL,
			CreatedAt:  r.CreatedAt,
		}
	}
	return out, nil
}

type restPull struct {
	Number         int     `json:"number"`
	HTMLURL        string  `json:"html_url"`
	Title          string  `json:"title"`
	Body           *string `json:"body"`
	State          string  `json:"state"`
	Draft          bool    `json:"draft"`
	Merged         bool    `json:"merged"`
	MergedAt       *string `json:"merged_at"`
	MergeCommitSHA *string `json:"merge_commit_sha"`
	Labels         []struct {
		Name string `json:"name"`
	} `json:"labels"`
	Head struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo *struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
}

func (p *restPull) toPR() *PullRequest {
	pr := &PullRequest{
		Number:  p.Number,
		URL:     p.HTMLURL,
		Title:   p.Title,
		State:   p.State,
		Draft:   p.Draft,
		Merged:  p.Merged || p.MergedAt != nil,
		HeadRef: p.Head.Ref,
		HeadSHA: p.Head.SHA,
		BaseRef: p.Base.Ref,
	}
	if p.Body != nil {
		pr.Body = *p.Body
	}
	for _, l := range p.Labels {
		pr.Labels = append(pr.Labels, l.Name)
	}
	if pr.Merged && p.MergeCommitSHA != nil {
		pr.MergeCommit = *p.MergeCommitSHA
	}
	return pr
}

// FindPull finds an open pull request from head into base within this repository.
func (c *Client) FindPull(ctx context.Context, head, base string) (*PullRequest, error) {
	q := url.Values{
		"state":    {"open"},
		"head":     {c.repo.Owner + ":" + head},
		"base":     {base},
		"per_page": {"30"},
	}
	var pulls []restPull
	if err := c.rest.DoWithContext(ctx, "GET", c.repoPath("pulls")+"?"+q.Encode(), nil, &pulls); err != nil {
		return nil, fmt.Errorf("github: find pull %s -> %s: %w", head, base, err)
	}
	for i := range pulls {
		p := &pulls[i]
		if p.Head.Ref == head && p.Base.Ref == base && p.Head.Repo != nil &&
			strings.EqualFold(p.Head.Repo.FullName, c.repo.NameWithOwner()) {
			return p.toPR(), nil
		}
	}
	return nil, nil
}

// CreatePull opens a pull request.
func (c *Client) CreatePull(ctx context.Context, pull NewPull) (*PullRequest, error) {
	var resp restPull
	err := c.send(ctx, "POST", c.repoPath("pulls"), map[string]any{
		"title": pull.Title,
		"body":  pull.Body,
		"head":  pull.Head,
		"base":  pull.Base,
		"draft": pull.Draft,
	}, &resp)
	if err != nil {
		return nil, fmt.Errorf("github: create pull request: %w", err)
	}
	return resp.toPR(), nil
}

// UpdatePull updates title, body, or state of a pull request.
func (c *Client) UpdatePull(ctx context.Context, number int, update PullUpdate) (*PullRequest, error) {
	body := map[string]string{}
	if update.Title != nil {
		body["title"] = *update.Title
	}
	if update.Body != nil {
		body["body"] = *update.Body
	}
	if update.State != nil {
		body["state"] = *update.State
	}
	var resp restPull
	if err := c.send(ctx, "PATCH", c.repoPath("pulls", strconv.Itoa(number)), body, &resp); err != nil {
		return nil, fmt.Errorf("github: update pull #%d: %w", number, err)
	}
	return resp.toPR(), nil
}

// AddLabels adds labels to an issue or pull request, creating missing ones if needed.
func (c *Client) AddLabels(ctx context.Context, number int, labels []string) error {
	if len(labels) == 0 {
		return nil
	}
	path := c.repoPath("issues", strconv.Itoa(number), "labels")
	payload := map[string]any{"labels": labels}
	err := c.send(ctx, "POST", path, payload, nil)
	if err == nil {
		return nil
	}
	if !isHTTPStatus(err, 404) && !isHTTPStatus(err, 422) {
		return fmt.Errorf("github: add labels to #%d: %w", number, err)
	}
	for _, label := range labels {
		if cErr := c.send(ctx, "POST", c.repoPath("labels"), map[string]string{"name": label}, nil); cErr != nil && !isHTTPStatus(cErr, 422) {
			return fmt.Errorf("github: create label %q: %w", label, cErr)
		}
	}
	if err := c.send(ctx, "POST", path, payload, nil); err != nil {
		return fmt.Errorf("github: add labels to #%d: %w", number, err)
	}
	return nil
}

// Comment posts a comment on an issue or pull request.
func (c *Client) Comment(ctx context.Context, number int, body string) error {
	if err := c.send(ctx, "POST", c.repoPath("issues", strconv.Itoa(number), "comments"), map[string]string{"body": body}, nil); err != nil {
		return fmt.Errorf("github: comment on #%d: %w", number, err)
	}
	return nil
}

type restRelease struct {
	ID         int64   `json:"id"`
	TagName    string  `json:"tag_name"`
	Name       *string `json:"name"`
	Body       *string `json:"body"`
	HTMLURL    string  `json:"html_url"`
	Draft      bool    `json:"draft"`
	Prerelease bool    `json:"prerelease"`
	Target     string  `json:"target_commitish"`
}

func (r *restRelease) toRelease() *Release {
	out := &Release{
		ID:         r.ID,
		TagName:    r.TagName,
		URL:        r.HTMLURL,
		Draft:      r.Draft,
		Prerelease: r.Prerelease,
		Target:     r.Target,
	}
	if r.Name != nil {
		out.Name = *r.Name
	}
	if r.Body != nil {
		out.Body = *r.Body
	}
	return out
}

// ReleaseByTag returns the GitHub release (including drafts) for tag, or nil.
func (c *Client) ReleaseByTag(ctx context.Context, tag string) (*Release, error) {
	var resp restRelease
	err := c.rest.DoWithContext(ctx, "GET", c.repoPath("releases", "tags", escapeRef(tag)), nil, &resp)
	if err == nil {
		return resp.toRelease(), nil
	}
	if !isHTTPStatus(err, 404) {
		return nil, fmt.Errorf("github: get release %s: %w", tag, err)
	}
	// Drafts aren't indexed by tag endpoint; inspect recent releases.
	var list []restRelease
	if err := c.rest.DoWithContext(ctx, "GET", c.repoPath("releases")+"?per_page=100", nil, &list); err != nil {
		return nil, fmt.Errorf("github: list releases for %s: %w", tag, err)
	}
	for i := range list {
		if list[i].TagName == tag || (list[i].Draft && list[i].Name != nil && *list[i].Name == tag) {
			return list[i].toRelease(), nil
		}
	}
	return nil, nil
}

// CreateRelease creates a GitHub release.
func (c *Client) CreateRelease(ctx context.Context, rel NewRelease) (*Release, error) {
	body := map[string]any{
		"tag_name":   rel.TagName,
		"name":       rel.Name,
		"body":       rel.Body,
		"draft":      rel.Draft,
		"prerelease": rel.Prerelease,
	}
	if rel.Target != "" {
		body["target_commitish"] = rel.Target
	}
	if rel.MakeLatest != "" {
		body["make_latest"] = rel.MakeLatest
	}
	if rel.DiscussionCategory != "" {
		body["discussion_category_name"] = rel.DiscussionCategory
	}
	var resp restRelease
	if err := c.send(ctx, "POST", c.repoPath("releases"), body, &resp); err != nil {
		return nil, fmt.Errorf("github: create release %s: %w", rel.TagName, err)
	}
	return resp.toRelease(), nil
}

// UpdateRelease modifies an existing GitHub release.
func (c *Client) UpdateRelease(ctx context.Context, id int64, update ReleaseUpdate) (*Release, error) {
	body := map[string]any{}
	if update.TagName != "" {
		body["tag_name"] = update.TagName
	}
	if update.Name != nil {
		body["name"] = *update.Name
	}
	if update.Body != nil {
		body["body"] = *update.Body
	}
	if update.Draft != nil {
		body["draft"] = *update.Draft
	}
	if update.Prerelease != nil {
		body["prerelease"] = *update.Prerelease
	}
	if update.MakeLatest != "" {
		body["make_latest"] = update.MakeLatest
	}
	var resp restRelease
	if err := c.send(ctx, "PATCH", c.repoPath("releases", strconv.FormatInt(id, 10)), body, &resp); err != nil {
		return nil, fmt.Errorf("github: update release %d: %w", id, err)
	}
	return resp.toRelease(), nil
}
