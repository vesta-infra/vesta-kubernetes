package controllers

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/ecr"

	vestav1alpha1 "kubernetes.getvesta.sh/operator/api/v1alpha1"
)

// Amazon ECR registry credentials.
//
// ECR has no long-lived registry password. A registry login is a token from
// GetAuthorizationToken that expires after twelve hours, so a credential that stores one
// works for half a day and then every pull fails with ImagePullBackOff.
//
// An "ecr" credential stores an IAM access key instead: the username is the access key ID
// and the password is the secret access key. The operator trades the key for a token,
// writes the token into the pull Secret, and replaces it well before it expires. Builds
// mount the same Secret and app namespaces copy it on every app reconcile, so both pick up
// a fresh token without being told.

// FlavorECR is the registry flavor for Amazon ECR.
const FlavorECR = "ecr"

const (
	// A token is replaced halfway through the lifetime ECR gave it -- six hours for the
	// usual twelve. Generous enough that an operator restart, a slow reconcile queue or a
	// short AWS outage does not let it lapse. Decided when the token is issued and recorded
	// on the Secret, so a token AWS hands out with an unusually short life cannot make
	// every pass look due for refresh.

	// ecrMinRequeue stops a token that AWS issued with a short lifetime from turning into a
	// tight refresh loop.
	ecrMinRequeue = time.Minute

	// Annotations on the pull Secret recording which key produced its token and when the
	// token expires. Kept on the Secret rather than in status so that the decision to reuse
	// a token and the token itself can never disagree.
	ecrExpiresAnnotation     = "kubernetes.getvesta.sh/ecr-token-expires-at"
	ecrRefreshAnnotation     = "kubernetes.getvesta.sh/ecr-token-refresh-at"
	ecrFingerprintAnnotation = "kubernetes.getvesta.sh/ecr-credential"
)

// ecrHostPattern matches <account>.dkr.ecr[-fips].<region>.amazonaws.com[.cn].
var ecrHostPattern = regexp.MustCompile(`^\d{12}\.dkr\.ecr(?:-fips)?\.([a-z0-9-]+)\.amazonaws\.com(?:\.cn)?$`)

// ECRRegion returns the AWS region of an ECR registry host.
func ECRRegion(registry string) (string, bool) {
	host := strings.ToLower(strings.TrimSpace(registry))
	host = strings.TrimPrefix(strings.TrimPrefix(host, "https://"), "http://")
	host = strings.TrimSuffix(strings.SplitN(host, "/", 2)[0], ":443")
	m := ecrHostPattern.FindStringSubmatch(host)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// IsECRCredential reports whether a docker credential is an ECR access key.
//
// Only an explicit flavor counts. A credential on an ECR host without one is the
// workaround people used before this existed -- username AWS and a pasted token -- and
// treating that token as an access key would break a credential that works today.
func IsECRCredential(dc *vestav1alpha1.DockerSecretConfig) bool {
	return dc != nil && dc.Flavor == FlavorECR
}

// ECRToken is a registry login issued by ECR.
type ECRToken struct {
	Username  string
	Password  string
	ExpiresAt time.Time
}

// ECRTokenSource exchanges an IAM access key for an ECR registry login. An interface so
// the reconciler can be tested without AWS.
type ECRTokenSource interface {
	Token(ctx context.Context, region, accessKeyID, secretAccessKey string) (ECRToken, error)
}

// AWSECRTokenSource calls ECR's GetAuthorizationToken.
type AWSECRTokenSource struct{}

func (AWSECRTokenSource) Token(ctx context.Context, region, accessKeyID, secretAccessKey string) (ECRToken, error) {
	client := ecr.New(ecr.Options{
		Region:      region,
		Credentials: aws.NewCredentialsCache(credentials.NewStaticCredentialsProvider(accessKeyID, secretAccessKey, "")),
	})
	out, err := client.GetAuthorizationToken(ctx, &ecr.GetAuthorizationTokenInput{})
	if err != nil {
		return ECRToken{}, fmt.Errorf("ECR refused the access key: %w", err)
	}
	if len(out.AuthorizationData) == 0 || out.AuthorizationData[0].AuthorizationToken == nil {
		return ECRToken{}, fmt.Errorf("ECR returned no authorization token")
	}
	return decodeECRToken(aws.ToString(out.AuthorizationData[0].AuthorizationToken), aws.ToTime(out.AuthorizationData[0].ExpiresAt))
}

// decodeECRToken splits ECR's base64 "user:password" token.
func decodeECRToken(token string, expiresAt time.Time) (ECRToken, error) {
	raw, err := base64.StdEncoding.DecodeString(token)
	if err != nil {
		return ECRToken{}, fmt.Errorf("ECR returned an unreadable token: %w", err)
	}
	user, pass, ok := strings.Cut(string(raw), ":")
	if !ok || user == "" || pass == "" {
		return ECRToken{}, fmt.Errorf("ECR returned a token in an unexpected format")
	}
	if expiresAt.IsZero() {
		// Not expected, but a token with no expiry is assumed to have the documented one.
		expiresAt = time.Now().Add(12 * time.Hour)
	}
	return ECRToken{Username: user, Password: pass, ExpiresAt: expiresAt}, nil
}

// ecrFingerprint identifies the key a token was issued for, so changing the access key or
// the registry replaces the token at once rather than at its next scheduled refresh. A hash
// rather than the key itself, because annotations are readable by anyone who can read the
// Secret's metadata.
func ecrFingerprint(registry, accessKeyID, secretAccessKey string) string {
	sum := sha256.Sum256([]byte(registry + "\x00" + accessKeyID + "\x00" + secretAccessKey))
	return hex.EncodeToString(sum[:8])
}

// ecrRefreshAt is when a token issued at issuedAt and expiring at expiresAt is replaced.
func ecrRefreshAt(issuedAt, expiresAt time.Time) time.Time {
	return issuedAt.Add(expiresAt.Sub(issuedAt) / 2)
}

// reusableECRToken reports whether the pull Secret already holds a token for this key that
// is not yet due for refresh, and when it is due.
//
// This is what keeps reconciling from looping: the controller watches the Secrets it owns,
// so fetching a fresh token on every pass would update the Secret, which triggers another
// pass, which fetches another token.
func reusableECRToken(annotations map[string]string, data map[string][]byte, fingerprint string, now time.Time) (time.Time, bool) {
	if annotations[ecrFingerprintAnnotation] != fingerprint || len(data[".dockerconfigjson"]) == 0 {
		return time.Time{}, false
	}
	refreshAt, err := time.Parse(time.RFC3339, annotations[ecrRefreshAnnotation])
	if err != nil || !now.Before(refreshAt) {
		return time.Time{}, false
	}
	return refreshAt, true
}

// ecrRequeueAfter is how long to wait until refreshAt.
func ecrRequeueAfter(refreshAt, now time.Time) time.Duration {
	wait := refreshAt.Sub(now)
	if wait < ecrMinRequeue {
		return ecrMinRequeue
	}
	return wait
}
