// Package github provides GitHub repository URL helpers and API clients.
package github

import (
	"net/url"
	"strconv"
	"strings"
)

// DefaultHost is the public GitHub hostname.
const DefaultHost = "github.com"

// Repo identifies a GitHub repository.
type Repo struct {
	Host  string
	Owner string
	Name  string
}

// NameWithOwner returns "owner/name".
func (r Repo) NameWithOwner() string { return r.Owner + "/" + r.Name }

func (r Repo) host() string {
	if r.Host == "" {
		return DefaultHost
	}
	return r.Host
}

// URL returns the web URL of the repository.
func (r Repo) URL() string {
	return "https://" + r.host() + "/" + url.PathEscape(r.Owner) + "/" + url.PathEscape(r.Name)
}

// CommitURL returns the web URL for a commit.
func (r Repo) CommitURL(hash string) string { return r.URL() + "/commit/" + url.PathEscape(hash) }

// PullURL returns the web URL for a pull request.
func (r Repo) PullURL(number int) string { return r.URL() + "/pull/" + strconv.Itoa(number) }

// IssueURL returns the web URL for an issue (GitHub redirects PR numbers).
func (r Repo) IssueURL(number int) string { return r.URL() + "/issues/" + strconv.Itoa(number) }

// CompareURL returns the web URL comparing two refs.
func (r Repo) CompareURL(from, to string) string {
	return r.URL() + "/compare/" + escapeRef(from) + "..." + escapeRef(to)
}

// TagURL returns the release page URL for a tag.
func (r Repo) TagURL(tag string) string { return r.URL() + "/releases/tag/" + escapeRef(tag) }

// UserURL returns the profile URL for a user or bot login.
func (r Repo) UserURL(login string) string {
	if app, ok := strings.CutSuffix(login, "[bot]"); ok {
		return "https://" + r.host() + "/apps/" + url.PathEscape(app)
	}
	return "https://" + r.host() + "/" + url.PathEscape(login)
}

func escapeRef(ref string) string {
	parts := strings.Split(ref, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}
