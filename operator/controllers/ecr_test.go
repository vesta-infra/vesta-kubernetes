package controllers

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	vestav1alpha1 "kubernetes.getvesta.sh/operator/api/v1alpha1"
)

const testECRHost = "123456789012.dkr.ecr.eu-west-1.amazonaws.com"

func TestECRRegionIsReadFromTheHost(t *testing.T) {
	cases := map[string]string{
		testECRHost: "eu-west-1",
		"https://123456789012.dkr.ecr.us-east-1.amazonaws.com/": "us-east-1",
		"123456789012.dkr.ecr.us-east-1.amazonaws.com:443":      "us-east-1",
		"123456789012.dkr.ecr-fips.us-gov-west-1.amazonaws.com": "us-gov-west-1",
		"123456789012.dkr.ecr.cn-north-1.amazonaws.com.cn":      "cn-north-1",
		"123456789012.DKR.ECR.ap-southeast-2.AMAZONAWS.COM":     "ap-southeast-2",
	}
	for host, want := range cases {
		if got, ok := ECRRegion(host); !ok || got != want {
			t.Errorf("ECRRegion(%q) = %q, %v; want %q", host, got, ok, want)
		}
	}
	for _, host := range []string{"ghcr.io", "public.ecr.aws", "12345.dkr.ecr.eu-west-1.amazonaws.com", "evil.com/123456789012.dkr.ecr.eu-west-1.amazonaws.com"} {
		if _, ok := ECRRegion(host); ok {
			t.Errorf("ECRRegion(%q) accepted a host that is not a private ECR registry", host)
		}
	}
}

// A credential on an ECR host without the flavor is the old workaround: username AWS and a
// pasted token. Treating that token as an access key would break pulls that work today.
func TestOnlyAnExplicitFlavorMakesAnECRCredential(t *testing.T) {
	if IsECRCredential(&vestav1alpha1.DockerSecretConfig{Registry: testECRHost, Username: "AWS"}) {
		t.Error("an ECR host without the ecr flavor was treated as an access key")
	}
	if !IsECRCredential(&vestav1alpha1.DockerSecretConfig{Registry: testECRHost, Flavor: FlavorECR}) {
		t.Error("the ecr flavor was not recognised")
	}
}

func TestECRTokenIsDecoded(t *testing.T) {
	exp := time.Date(2026, 12, 18, 16, 0, 0, 0, time.UTC)
	tok, err := decodeECRToken(base64.StdEncoding.EncodeToString([]byte("AWS:eyJwYXlsb2FkIjoi")), exp)
	if err != nil || tok.Username != "AWS" || tok.Password != "eyJwYXlsb2FkIjoi" || !tok.ExpiresAt.Equal(exp) {
		t.Fatalf("decodeECRToken = %+v, %v", tok, err)
	}
	if _, err := decodeECRToken("not base64!", exp); err == nil {
		t.Error("an unreadable token was accepted")
	}
	if _, err := decodeECRToken(base64.StdEncoding.EncodeToString([]byte("no-colon")), exp); err == nil {
		t.Error("a token without user:password was accepted")
	}
}

// Refreshing halfway through the granted lifetime, decided at issue time: a token issued
// with an unusually short life must not make every pass look due.
func TestRefreshIsHalfwayThroughTheLifetime(t *testing.T) {
	issued := time.Date(2026, 12, 18, 4, 0, 0, 0, time.UTC)
	if got := ecrRefreshAt(issued, issued.Add(12*time.Hour)); !got.Equal(issued.Add(6 * time.Hour)) {
		t.Errorf("refresh at %v, want 6h after issue", got)
	}
	if got := ecrRequeueAfter(issued.Add(10*time.Second), issued); got != ecrMinRequeue {
		t.Errorf("a refresh due in 10s requeued after %v, want the %v floor", got, ecrMinRequeue)
	}
}

type fakeECR struct {
	calls int
	err   error
	// lifetime of issued tokens; zero means twelve hours
	lifetime time.Duration
}

func (f *fakeECR) Token(_ context.Context, region, accessKeyID, secretAccessKey string) (ECRToken, error) {
	f.calls++
	if f.err != nil {
		return ECRToken{}, f.err
	}
	if region != "eu-west-1" || accessKeyID == "" || secretAccessKey == "" {
		return ECRToken{}, errors.New("unexpected token request")
	}
	life := f.lifetime
	if life == 0 {
		life = 12 * time.Hour
	}
	return ECRToken{Username: "AWS", Password: "token-" + string(rune('0'+f.calls)), ExpiresAt: time.Now().Add(life)}, nil
}

func ecrFixture(t *testing.T, ecr *fakeECR) (*VestaSecretReconciler, client.Client) {
	t.Helper()
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = vestav1alpha1.AddToScheme(scheme)

	password := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "vesta-registry-ecr", Namespace: "vesta-system"},
		Data:       map[string][]byte{RegistryPasswordKey: []byte("wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY")},
	}
	vs := &vestav1alpha1.VestaSecret{
		ObjectMeta: metav1.ObjectMeta{Name: "ecr", Namespace: "vesta-system"},
		Spec: vestav1alpha1.VestaSecretSpec{
			Type: "kubernetes.io/dockerconfigjson",
			DockerConfig: &vestav1alpha1.DockerSecretConfig{
				Registry:          testECRHost,
				Username:          "AKIAIOSFODNN7EXAMPLE",
				Flavor:            FlavorECR,
				PasswordSecretRef: &vestav1alpha1.DrainSecretRef{Name: "vesta-registry-ecr", Key: RegistryPasswordKey},
			},
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(password, vs).
		WithStatusSubresource(&vestav1alpha1.VestaSecret{}).Build()
	return &VestaSecretReconciler{Client: c, Scheme: scheme, ECR: ecr}, c
}

func reconcileECR(t *testing.T, r *VestaSecretReconciler) ctrl.Result {
	t.Helper()
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKey{Namespace: "vesta-system", Name: "ecr"}})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	return res
}

func pullLogin(t *testing.T, c client.Client) (user, pass string) {
	t.Helper()
	var s corev1.Secret
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: "vesta-system", Name: "ecr"}, &s); err != nil {
		t.Fatalf("pull Secret: %v", err)
	}
	var cfg struct {
		Auths map[string]struct{ Username, Password string } `json:"auths"`
	}
	if err := json.Unmarshal(s.Data[".dockerconfigjson"], &cfg); err != nil {
		t.Fatalf("docker config: %v", err)
	}
	a, ok := cfg.Auths[testECRHost]
	if !ok {
		t.Fatalf("docker config has no entry for %s: %s", testECRHost, s.Data[".dockerconfigjson"])
	}
	return a.Username, a.Password
}

// The pull Secret carries the ECR login, never the access key it was traded for.
func TestReconcileWritesAnECRLogin(t *testing.T) {
	ecr := &fakeECR{}
	r, c := ecrFixture(t, ecr)

	res := reconcileECR(t, r)

	user, pass := pullLogin(t, c)
	if user != "AWS" || pass != "token-1" {
		t.Errorf("pull login = %s:%s, want AWS:token-1", user, pass)
	}
	if res.RequeueAfter < 5*time.Hour || res.RequeueAfter > 6*time.Hour {
		t.Errorf("next refresh in %v, want about 6h", res.RequeueAfter)
	}
	var vs vestav1alpha1.VestaSecret
	_ = c.Get(context.Background(), client.ObjectKey{Namespace: "vesta-system", Name: "ecr"}, &vs)
	if !vs.Status.Synced || vs.Status.TokenExpiresAt == "" {
		t.Errorf("status = %+v, want synced with a token expiry", vs.Status)
	}
}

// The controller watches the Secrets it owns. Fetching a token on every pass would update
// the Secret, trigger another pass and fetch again, forever.
func TestReconcileReusesAValidToken(t *testing.T) {
	ecr := &fakeECR{}
	r, c := ecrFixture(t, ecr)

	for i := 0; i < 3; i++ {
		reconcileECR(t, r)
	}
	if ecr.calls != 1 {
		t.Errorf("three passes fetched %d tokens, want 1", ecr.calls)
	}
	if _, pass := pullLogin(t, c); pass != "token-1" {
		t.Errorf("pull login password = %s, want the first token kept", pass)
	}
}

func TestReconcileRefreshesATokenThatIsDue(t *testing.T) {
	ecr := &fakeECR{}
	r, c := ecrFixture(t, ecr)
	reconcileECR(t, r)

	// Make the stored token due by moving its refresh time into the past.
	var s corev1.Secret
	_ = c.Get(context.Background(), client.ObjectKey{Namespace: "vesta-system", Name: "ecr"}, &s)
	s.Annotations[ecrRefreshAnnotation] = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	if err := c.Update(context.Background(), &s); err != nil {
		t.Fatal(err)
	}

	reconcileECR(t, r)
	if ecr.calls != 2 {
		t.Errorf("a due token led to %d fetches, want 2", ecr.calls)
	}
	if _, pass := pullLogin(t, c); pass != "token-2" {
		t.Errorf("pull login password = %s, want the refreshed token", pass)
	}
}

// Rotating the access key has to replace the token at once. Waiting for the next scheduled
// refresh would keep pulling with a token minted from a key that may already be revoked.
func TestReconcileReplacesTheTokenWhenTheKeyChanges(t *testing.T) {
	ecr := &fakeECR{}
	r, c := ecrFixture(t, ecr)
	reconcileECR(t, r)

	var pw corev1.Secret
	_ = c.Get(context.Background(), client.ObjectKey{Namespace: "vesta-system", Name: "vesta-registry-ecr"}, &pw)
	pw.Data[RegistryPasswordKey] = []byte("rotated-secret-access-key")
	if err := c.Update(context.Background(), &pw); err != nil {
		t.Fatal(err)
	}

	reconcileECR(t, r)
	if ecr.calls != 2 {
		t.Errorf("a rotated key led to %d fetches, want 2", ecr.calls)
	}
}

func TestReconcileReportsAnECRFailure(t *testing.T) {
	ecr := &fakeECR{err: errors.New("UnrecognizedClientException: The security token included in the request is invalid")}
	r, c := ecrFixture(t, ecr)

	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKey{Namespace: "vesta-system", Name: "ecr"}})
	if err == nil {
		t.Fatal("a refused access key reconciled without error")
	}
	var vs vestav1alpha1.VestaSecret
	_ = c.Get(context.Background(), client.ObjectKey{Namespace: "vesta-system", Name: "ecr"}, &vs)
	if vs.Status.Synced {
		t.Error("status says synced after ECR refused the key")
	}
}

// A token issued with a very short life must not spin the reconciler.
func TestAShortLivedTokenDoesNotSpin(t *testing.T) {
	ecr := &fakeECR{lifetime: 30 * time.Second}
	r, _ := ecrFixture(t, ecr)

	res := reconcileECR(t, r)
	if res.RequeueAfter < ecrMinRequeue {
		t.Errorf("requeue after %v, want at least %v", res.RequeueAfter, ecrMinRequeue)
	}
	reconcileECR(t, r)
	if ecr.calls != 1 {
		t.Errorf("an immediate second pass fetched again (%d fetches)", ecr.calls)
	}
}
