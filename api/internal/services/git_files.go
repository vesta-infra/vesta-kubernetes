package services

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"kubernetes.getvesta.sh/api/internal/git"
)

// Reading files from the git hosts, each through its own API.

var (
	_ git.FileReader = (*GitHubProvider)(nil)
	_ git.FileReader = (*GitLabProvider)(nil)
	_ git.FileReader = (*BitbucketProvider)(nil)
)

// gitFilesClient follows redirects, which GitHub answers an archive with, but does not take
// the token along to another host.
var gitFilesClient = &http.Client{
	Timeout: 2 * time.Minute,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return fmt.Errorf("too many redirects")
		}
		if req.URL.Host != via[0].URL.Host {
			req.Header.Del("PRIVATE-TOKEN")
			req.Header.Del("Authorization")
		}
		return nil
	},
}

// errGitNotFound is a 404. The hosts also answer one for what a token may not see.
var errGitNotFound = fmt.Errorf("not found, or this connection cannot see it")

func gitFetch(ctx context.Context, cred git.Credential, host, endpoint string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	cred.Apply(req)
	resp, err := gitFilesClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("could not reach %s: %w", host, err)
	}
	if resp.StatusCode == http.StatusOK {
		return resp.Body, nil
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNotFound:
		return nil, errGitNotFound
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, fmt.Errorf("%s refused the connection's credentials (HTTP %d); they need read access to the repository", host, resp.StatusCode)
	}
	return nil, fmt.Errorf("%s answered HTTP %d", host, resp.StatusCode)
}

func gitFetchJSON(ctx context.Context, cred git.Credential, host, endpoint string, into interface{}) error {
	body, err := gitFetch(ctx, cred, host, endpoint)
	if err != nil {
		return err
	}
	defer body.Close()
	return json.NewDecoder(io.LimitReader(body, 8<<20)).Decode(into)
}

func headResult(sha, branch string, repo git.RepoRef, err error) (string, error) {
	if err == errGitNotFound || (err == nil && sha == "") {
		return "", fmt.Errorf("branch %q of %s was not found, or this connection cannot see it", branch, repo)
	}
	return sha, err
}

// fetchArchive reads the files out of an archive. The commit is known to exist by now, so a
// 404 means the folder does not.
func fetchArchive(ctx context.Context, cred git.Credential, host, endpoint, dir string, nested bool) (map[string][]byte, error) {
	set := git.NewFileSet(dir)
	body, err := gitFetch(ctx, cred, host, endpoint)
	if err == errGitNotFound {
		return set.Files, nil
	}
	if err != nil {
		return nil, err
	}
	defer body.Close()
	return set.Files, set.AddArchive(body, nested)
}

// escapePath escapes a path but keeps its slashes.
func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}

func (p *GitHubProvider) Head(ctx context.Context, conn git.Connection, repo git.RepoRef, branch string) (string, error) {
	cred, err := p.CredentialFor(ctx, conn, repo)
	if err != nil {
		return "", err
	}
	var out struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	err = gitFetchJSON(ctx, cred, repo.Host, p.api+"/repos/"+repo.Path+"/git/ref/heads/"+escapePath(branch), &out)
	return headResult(out.Object.SHA, branch, repo, err)
}

func (p *GitHubProvider) YAMLFiles(ctx context.Context, conn git.Connection, repo git.RepoRef, sha, dir string) (map[string][]byte, error) {
	cred, err := p.CredentialFor(ctx, conn, repo)
	if err != nil {
		return nil, err
	}
	return fetchArchive(ctx, cred, repo.Host, p.api+"/repos/"+repo.Path+"/tarball/"+url.PathEscape(sha), dir, true)
}

func (p *GitLabProvider) Head(ctx context.Context, conn git.Connection, repo git.RepoRef, branch string) (string, error) {
	cred, err := p.CredentialFor(ctx, conn, repo)
	if err != nil {
		return "", err
	}
	var out struct {
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	err = gitFetchJSON(ctx, cred, repo.Host, p.apiBase(conn)+"/projects/"+gitlabProjectID(repo)+"/repository/branches/"+url.PathEscape(branch), &out)
	return headResult(out.Commit.ID, branch, repo, err)
}

func (p *GitLabProvider) YAMLFiles(ctx context.Context, conn git.Connection, repo git.RepoRef, sha, dir string) (map[string][]byte, error) {
	cred, err := p.CredentialFor(ctx, conn, repo)
	if err != nil {
		return nil, err
	}
	q := url.Values{"sha": {sha}}
	if d := git.CleanDir(dir); d != "" {
		q.Set("path", d)
	}
	return fetchArchive(ctx, cred, repo.Host, p.apiBase(conn)+"/projects/"+gitlabProjectID(repo)+"/repository/archive.tar.gz?"+q.Encode(), dir, true)
}

func (p *BitbucketProvider) Head(ctx context.Context, conn git.Connection, repo git.RepoRef, branch string) (string, error) {
	cred, err := p.CredentialFor(ctx, conn, repo)
	if err != nil {
		return "", err
	}
	if !isDataCenter(conn) {
		var out struct {
			Target struct {
				Hash string `json:"hash"`
			} `json:"target"`
		}
		err = gitFetchJSON(ctx, cred, repo.Host, p.apiBase(conn)+"/repositories/"+repo.Path+"/refs/branches/"+escapePath(branch), &out)
		return headResult(out.Target.Hash, branch, repo, err)
	}
	// Data Center searches branches by part of their name.
	var out struct {
		Values []struct {
			DisplayID    string `json:"displayId"`
			LatestCommit string `json:"latestCommit"`
		} `json:"values"`
	}
	err = gitFetchJSON(ctx, cred, repo.Host, p.repoURL(conn, repo)+"/branches?limit=1000&filterText="+url.QueryEscape(branch), &out)
	sha := ""
	for _, b := range out.Values {
		if b.DisplayID == branch {
			sha = b.LatestCommit
		}
	}
	return headResult(sha, branch, repo, err)
}

// repoURL is a repository in Data Center's API.
func (p *BitbucketProvider) repoURL(conn git.Connection, repo git.RepoRef) string {
	return p.apiBase(conn) + "/projects/" + url.PathEscape(repo.Owner()) + "/repos/" + url.PathEscape(repo.Name())
}

func (p *BitbucketProvider) YAMLFiles(ctx context.Context, conn git.Connection, repo git.RepoRef, sha, dir string) (map[string][]byte, error) {
	cred, err := p.CredentialFor(ctx, conn, repo)
	if err != nil {
		return nil, err
	}
	dir = git.CleanDir(dir)
	if isDataCenter(conn) {
		q := url.Values{"at": {sha}, "format": {"tar.gz"}}
		if dir != "" {
			q.Set("path", dir)
		}
		return fetchArchive(ctx, cred, repo.Host, p.repoURL(conn, repo)+"/archive?"+q.Encode(), dir, false)
	}

	// Cloud's API has no archives, but lists and serves single files.
	src := p.apiBase(conn) + "/repositories/" + repo.Path + "/src/" + url.PathEscape(sha) + "/"
	set := git.NewFileSet(dir)
	add := func(name string) error {
		body, err := gitFetch(ctx, cred, repo.Host, src+escapePath(name))
		if err != nil {
			return fmt.Errorf("reading %s: %w", name, err)
		}
		defer body.Close()
		return set.Add(name, body)
	}
	if git.IsYAML(dir) {
		return set.Files, add(dir)
	}
	next := src + "?pagelen=100&max_depth=10"
	if dir != "" {
		next = src + escapePath(dir) + "/?pagelen=100&max_depth=10"
	}
	for next != "" {
		var page struct {
			Values []struct {
				Path string `json:"path"`
				Type string `json:"type"`
			} `json:"values"`
			Next string `json:"next"`
		}
		if err := gitFetchJSON(ctx, cred, repo.Host, next, &page); err == errGitNotFound {
			return set.Files, nil
		} else if err != nil {
			return nil, err
		}
		for _, f := range page.Values {
			if f.Type == "commit_file" && set.Wants(f.Path) {
				if err := add(f.Path); err != nil {
					return nil, err
				}
			}
		}
		if next = page.Next; next != "" && !strings.HasPrefix(next, p.apiBase(conn)+"/") {
			return nil, fmt.Errorf("%s pointed the file list at another server", repo.Host)
		}
	}
	return set.Files, nil
}
