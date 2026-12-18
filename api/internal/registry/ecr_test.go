package registry

import (
	"context"
	"errors"
	"testing"
	"time"
)

const testECRHost = "123456789012.dkr.ecr.eu-west-1.amazonaws.com"

type fakeECR struct {
	logins, listings int
	err              error
	expires          time.Time
}

func (f *fakeECR) login(_ context.Context, region, accessKeyID, secretAccessKey string) (ecrLogin, error) {
	f.logins++
	if f.err != nil {
		return ecrLogin{}, f.err
	}
	if region != "eu-west-1" || accessKeyID != "AKIAIOSFODNN7EXAMPLE" || secretAccessKey == "" {
		return ecrLogin{}, errors.New("unexpected login request")
	}
	exp := f.expires
	if exp.IsZero() {
		exp = time.Now().Add(12 * time.Hour)
	}
	return ecrLogin{username: "AWS", password: "token", expires: exp}, nil
}

func (f *fakeECR) repositories(_ context.Context, region, _, _ string) ([]string, error) {
	f.listings++
	return []string{"checkout-api", "team/payments-api"}, nil
}

func ecrCreds() Credentials {
	return Credentials{Registry: testECRHost, Username: "AKIAIOSFODNN7EXAMPLE", Password: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", Flavor: FlavorECR}
}

func TestECRRegion(t *testing.T) {
	for host, want := range map[string]string{
		testECRHost: "eu-west-1",
		"https://123456789012.dkr.ecr.us-east-1.amazonaws.com/": "us-east-1",
		"123456789012.dkr.ecr.cn-north-1.amazonaws.com.cn":      "cn-north-1",
	} {
		if got, ok := ECRRegion(host); !ok || got != want {
			t.Errorf("ECRRegion(%q) = %q, %v; want %q", host, got, ok, want)
		}
	}
	if _, ok := ECRRegion("public.ecr.aws"); ok {
		t.Error("ECR Public was taken for a private registry")
	}
}

// Detecting ECR from the host would reinterpret the pasted login tokens people store today
// as access keys, and break them.
func TestECRIsNeverDetectedFromTheHost(t *testing.T) {
	if got := DetectFlavor(testECRHost); got == FlavorECR {
		t.Errorf("DetectFlavor(%q) = %q; ECR must be chosen explicitly", testECRHost, got)
	}
}

func TestValidateECRCredential(t *testing.T) {
	if err := ValidateECRCredential(testECRHost, "AKIAIOSFODNN7EXAMPLE"); err != nil {
		t.Errorf("a valid credential was refused: %v", err)
	}
	if err := ValidateECRCredential("ghcr.io", "AKIAIOSFODNN7EXAMPLE"); err == nil {
		t.Error("a non-ECR host was accepted")
	}
	if err := ValidateECRCredential(testECRHost, "ASIAIOSFODNN7EXAMPLE"); err == nil {
		t.Error("a temporary access key was accepted")
	}
}

// The v2 API is given the traded login, never the access key, and the login is reused until
// it is close to expiring rather than fetched per request.
func TestECRLoginIsTradedAndCached(t *testing.T) {
	f := &fakeECR{}
	c := NewClient()
	c.ecr = f

	for i := 0; i < 3; i++ {
		got, err := c.registryLogin(context.Background(), ecrCreds())
		if err != nil {
			t.Fatal(err)
		}
		if got.Username != "AWS" || got.Password != "token" {
			t.Fatalf("login = %s:%s, want AWS:token", got.Username, got.Password)
		}
	}
	if f.logins != 1 {
		t.Errorf("three requests made %d logins, want 1", f.logins)
	}

	// A different secret is a different credential, not a cache hit.
	other := ecrCreds()
	other.Password = "rotated"
	if _, err := c.registryLogin(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	if f.logins != 2 {
		t.Errorf("a rotated key reused the old login (%d logins)", f.logins)
	}
}

func TestAnExpiringECRLoginIsReplaced(t *testing.T) {
	f := &fakeECR{expires: time.Now().Add(2 * time.Minute)}
	c := NewClient()
	c.ecr = f

	_, _ = c.registryLogin(context.Background(), ecrCreds())
	_, _ = c.registryLogin(context.Background(), ecrCreds())
	if f.logins != 2 {
		t.Errorf("a login two minutes from expiry was reused (%d logins)", f.logins)
	}
}

func TestOtherFlavorsAreUntouched(t *testing.T) {
	f := &fakeECR{}
	c := NewClient()
	c.ecr = f
	in := Credentials{Registry: testECRHost, Username: "AWS", Password: "pasted-token"}
	got, err := c.registryLogin(context.Background(), in)
	if err != nil || got != in || f.logins != 0 {
		t.Errorf("a non-ECR credential was rewritten: %+v, %v, %d logins", got, err, f.logins)
	}
}

func TestECRRefusalIsReported(t *testing.T) {
	c := NewClient()
	c.ecr = &fakeECR{err: errors.New("AWS rejected this access key: UnrecognizedClientException")}
	err := c.Ping(context.Background(), ecrCreds())
	if err == nil || err.Error() != "AWS rejected this access key: UnrecognizedClientException" {
		t.Errorf("Ping = %v, want the AWS refusal", err)
	}
}

func TestECRRepositoriesUseTheECRAPI(t *testing.T) {
	f := &fakeECR{}
	c := NewClient()
	c.ecr = f
	repos, err := c.ListRepositories(context.Background(), ecrCreds())
	if err != nil || len(repos) != 2 || f.listings != 1 {
		t.Errorf("ListRepositories = %v, %v (listings %d)", repos, err, f.listings)
	}
}
