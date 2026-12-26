package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kubernetes.getvesta.sh/api/internal/git"
)

// GitHub by access token, for people who do not want to create a GitHub App.
//
// The token does everything the App's minted tokens do. What it cannot do is receive
// webhooks on its own: each repository needs one pointed at the connection's URL.

// ErrTokenRejected means GitHub does not accept a token at all.
var ErrTokenRejected = errors.New("GitHub does not accept this token; it may be mistyped, expired or revoked")

var githubTokenClient = &http.Client{Timeout: 15 * time.Second}

func usesToken(conn git.Connection) bool { return conn.Metadata[git.AuthKey] == git.AuthToken }

func (p *GitHubProvider) token(ctx context.Context, conn git.Connection) (string, error) {
	if p.app == nil || conn.SecretName == "" {
		return "", fmt.Errorf("connection has no credential")
	}
	secret, err := p.app.clientset.CoreV1().Secrets(vestaNamespace).Get(ctx, conn.SecretName, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("read github token: %w", err)
	}
	token := strings.TrimSpace(string(secret.Data["token"]))
	if token == "" {
		return "", fmt.Errorf("connection secret %s holds no token", conn.SecretName)
	}
	return token, nil
}

// CheckToken asks GitHub whether a token is valid. Only a definite refusal is
// ErrTokenRejected; being unable to ask is a different error.
func (p *GitHubProvider) CheckToken(ctx context.Context, token string) error {
	var user struct{}
	return p.getWithToken(ctx, token, "/user", &user)
}

func (p *GitHubProvider) listTokenRepos(ctx context.Context, conn git.Connection) ([]git.Repo, error) {
	token, err := p.token(ctx, conn)
	if err != nil {
		return nil, err
	}
	var out []git.Repo
	for page := 1; ; page++ {
		var repos []struct {
			FullName      string `json:"full_name"`
			Private       bool   `json:"private"`
			DefaultBranch string `json:"default_branch"`
		}
		if err := p.getWithToken(ctx, token, fmt.Sprintf("/user/repos?per_page=100&sort=pushed&page=%d", page), &repos); err != nil {
			return nil, err
		}
		for _, r := range repos {
			ref, err := git.ParseRepoRef(git.ProviderGitHub, conn.Host, r.FullName)
			if err != nil {
				continue
			}
			out = append(out, git.Repo{Ref: ref, Private: r.Private, DefaultRef: r.DefaultBranch, ConnectionID: conn.ID})
		}
		// The cap keeps a picker usable for an account that can see tens of thousands.
		if len(repos) < 100 || page == 20 {
			return out, nil
		}
	}
}

func (p *GitHubProvider) listTokenBranches(ctx context.Context, conn git.Connection, repo git.RepoRef) ([]string, error) {
	token, err := p.token(ctx, conn)
	if err != nil {
		return nil, err
	}
	var branches []struct {
		Name string `json:"name"`
	}
	if err := p.getWithToken(ctx, token, "/repos/"+repo.Path+"/branches?per_page=100", &branches); err != nil {
		return nil, err
	}
	names := make([]string, len(branches))
	for i, b := range branches {
		names[i] = b.Name
	}
	return names, nil
}

func (p *GitHubProvider) getWithToken(ctx context.Context, token, path string, into interface{}) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.api+path, nil)
	if err != nil {
		return err
	}
	githubCredential(token).Apply(req)
	req.Header.Set("Accept", "application/vnd.github+json")

	resp, err := githubTokenClient.Do(req)
	if err != nil {
		return fmt.Errorf("could not reach GitHub: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return ErrTokenRejected
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return fmt.Errorf("read GitHub's answer: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(body, &e)
		return fmt.Errorf("GitHub answered HTTP %d: %s", resp.StatusCode, e.Message)
	}
	return json.Unmarshal(body, into)
}
