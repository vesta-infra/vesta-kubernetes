package registry

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
)

// Amazon ECR.
//
// An "ecr" credential holds an IAM access key -- username is the access key ID, password the
// secret access key -- because ECR has no long-lived registry password. Before talking to
// the registry the key is exchanged for a login from GetAuthorizationToken, which the v2
// API then accepts as basic auth. The operator does the same exchange for the pull Secret
// and keeps it refreshed; this side only needs a login long enough to answer the UI.
//
// Repositories are listed with ECR's own DescribeRepositories: ECR does not implement
// /v2/_catalog.

var ecrHostPattern = regexp.MustCompile(`^\d{12}\.dkr\.ecr(?:-fips)?\.([a-z0-9-]+)\.amazonaws\.com(?:\.cn)?$`)

// ECRRegion returns the AWS region of an ECR registry host.
func ECRRegion(registry string) (string, bool) {
	key, _ := NormalizeRegistry(registry)
	m := ecrHostPattern.FindStringSubmatch(strings.ToLower(key))
	if m == nil {
		return "", false
	}
	return m[1], true
}

// ValidateECRCredential reports a problem with an ECR credential before it is stored, in
// terms of what to do about it.
func ValidateECRCredential(registry, accessKeyID string) error {
	if _, ok := ECRRegion(registry); !ok {
		return fmt.Errorf("an Amazon ECR registry looks like <account-id>.dkr.ecr.<region>.amazonaws.com")
	}
	if strings.HasPrefix(accessKeyID, "ASIA") {
		// Temporary keys need a session token and expire within hours, which is the
		// problem this credential type exists to solve.
		return fmt.Errorf("that is a temporary access key (ASIA…); use an IAM user's long-term access key (AKIA…)")
	}
	return nil
}

type ecrLogin struct {
	username, password string
	expires            time.Time
}

// ecrAPI is the part of ECR this package uses. An interface so tests need no AWS.
type ecrAPI interface {
	login(ctx context.Context, region, accessKeyID, secretAccessKey string) (ecrLogin, error)
	repositories(ctx context.Context, region, accessKeyID, secretAccessKey string) ([]string, error)
}

type awsECR struct{}

func ecrClient(region, accessKeyID, secretAccessKey string) *ecr.Client {
	return ecr.New(ecr.Options{
		Region:      region,
		Credentials: aws.NewCredentialsCache(credentials.NewStaticCredentialsProvider(accessKeyID, secretAccessKey, "")),
	})
}

func (awsECR) login(ctx context.Context, region, accessKeyID, secretAccessKey string) (ecrLogin, error) {
	out, err := ecrClient(region, accessKeyID, secretAccessKey).GetAuthorizationToken(ctx, &ecr.GetAuthorizationTokenInput{})
	if err != nil {
		return ecrLogin{}, fmt.Errorf("AWS rejected this access key: %w", err)
	}
	if len(out.AuthorizationData) == 0 {
		return ecrLogin{}, fmt.Errorf("ECR returned no authorization token")
	}
	data := out.AuthorizationData[0]
	raw, err := base64.StdEncoding.DecodeString(aws.ToString(data.AuthorizationToken))
	if err != nil {
		return ecrLogin{}, fmt.Errorf("ECR returned an unreadable token: %w", err)
	}
	user, pass, ok := strings.Cut(string(raw), ":")
	if !ok {
		return ecrLogin{}, fmt.Errorf("ECR returned a token in an unexpected format")
	}
	expires := aws.ToTime(data.ExpiresAt)
	if expires.IsZero() {
		expires = time.Now().Add(12 * time.Hour)
	}
	return ecrLogin{username: user, password: pass, expires: expires}, nil
}

func (awsECR) repositories(ctx context.Context, region, accessKeyID, secretAccessKey string) ([]string, error) {
	pages := ecr.NewDescribeRepositoriesPaginator(ecrClient(region, accessKeyID, secretAccessKey), &ecr.DescribeRepositoriesInput{})
	var repos []string
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("could not list ECR repositories: %w", err)
		}
		for _, r := range page.Repositories {
			repos = append(repos, aws.ToString(r.RepositoryName))
		}
	}
	sort.Strings(repos)
	return repos, nil
}

// registryLogin returns the credentials to present to the registry's v2 API: the stored
// ones, or for an ECR access key a login traded for it, cached until shortly before it
// expires.
func (c *Client) registryLogin(ctx context.Context, creds Credentials) (Credentials, error) {
	if creds.flavor() != FlavorECR {
		return creds, nil
	}
	region, ok := ECRRegion(creds.Registry)
	if !ok {
		return Credentials{}, fmt.Errorf("%q is not an Amazon ECR registry", creds.Registry)
	}

	key := "ecr-login:" + ecrCacheKey(creds)
	c.mu.Lock()
	cached, hit := c.logins[key]
	c.mu.Unlock()
	if hit && time.Now().Before(cached.expires.Add(-5*time.Minute)) {
		return Credentials{Registry: creds.Registry, Username: cached.username, Password: cached.password, Flavor: FlavorGenericV2}, nil
	}

	login, err := c.ecr.login(ctx, region, creds.Username, creds.Password)
	if err != nil {
		return Credentials{}, err
	}
	c.mu.Lock()
	c.logins[key] = login
	c.mu.Unlock()
	return Credentials{Registry: creds.Registry, Username: login.username, Password: login.password, Flavor: FlavorGenericV2}, nil
}

func (c *Client) ecrRepositories(ctx context.Context, creds Credentials) ([]string, error) {
	region, ok := ECRRegion(creds.Registry)
	if !ok {
		return nil, fmt.Errorf("%q is not an Amazon ECR registry", creds.Registry)
	}
	return c.ecr.repositories(ctx, region, creds.Username, creds.Password)
}

// ecrCacheKey identifies a key without holding the secret itself in a map key.
func ecrCacheKey(creds Credentials) string {
	k, _ := NormalizeRegistry(creds.Registry)
	return k + "|" + creds.Username + "|" + fingerprint(creds.Password)
}

func fingerprint(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:8])
}
