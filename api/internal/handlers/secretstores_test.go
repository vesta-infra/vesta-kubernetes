package handlers

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"kubernetes.getvesta.sh/api/internal/bundle"
	"kubernetes.getvesta.sh/api/internal/k8s"
)

func storeHandler(t *testing.T) (*Handler, func(method, path, body string) *httptest.ResponseRecorder) {
	t.Helper()
	project := &unstructured.Unstructured{}
	if err := project.UnmarshalJSON([]byte(`{"apiVersion": "kubernetes.getvesta.sh/v1alpha1", "kind": "VestaProject",
		"metadata": {"name": "shop", "namespace": "vesta-system"}, "spec": {"environments": [{"name": "dev"}, {"name": "prod"}]}}`)); err != nil {
		t.Fatal(err)
	}
	h := newEnvHandler(t, project)
	h.K8s.Clientset = k8sfake.NewSimpleClientset()
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("role", "admin") })
	r.GET("/stores", h.ListSecretStores)
	r.POST("/stores", h.CreateSecretStore)
	r.PUT("/stores/:name", h.UpdateSecretStore)
	r.DELETE("/stores/:name", h.DeleteSecretStore)
	r.GET("/projects/:projectId/stores", h.ListProjectSecretStores)
	r.POST("/projects/:projectId/shared", h.CreateSharedSecret)
	r.GET("/projects/:projectId/shared", h.ListSharedSecrets)
	r.PUT("/projects/:projectId/shared/:name", h.UpdateSharedSecret)
	r.GET("/projects/:projectId/shared/:name/reveal", h.RevealSharedSecret)
	r.POST("/projects/:projectId/shared/:name/sync", h.SyncSharedSecret)
	r.PUT("/secrets/:secretId", h.UpdateSecret)
	return h, func(method, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w
	}
}

const mainStore = `{"name":"main","address":"https://vault.example.com/","authMethod":"token","credential":"s3cr3t","projects":["shop"],"pathPrefix":"apps/{project}"}`

func credentialOf(t *testing.T, h *Handler, store string) string {
	t.Helper()
	s, err := h.K8s.Clientset.CoreV1().Secrets("vesta-system").Get(context.Background(), "vesta-store-"+store, metav1.GetOptions{})
	if err != nil {
		return ""
	}
	return string(s.Data["credential"])
}

func expect(t *testing.T, w *httptest.ResponseRecorder, code int, text string) {
	t.Helper()
	if w.Code != code || !strings.Contains(w.Body.String(), text) {
		t.Errorf("got %d %s, want %d with %q", w.Code, w.Body, code, text)
	}
}

func TestStoreCredentialStaysOutOfTheStore(t *testing.T) {
	h, do := storeHandler(t)
	expect(t, do("POST", "/stores", mainStore), 201, `"hasCredential":true`)
	raw, _ := json.Marshal(getObj(t, h, k8s.VestaSecretStoreGVR, "main"))
	if strings.Contains(string(raw), "s3cr3t") || strings.Contains(do("GET", "/stores", "").Body.String(), "s3cr3t") {
		t.Error("the credential is readable from the store")
	}
	if credentialOf(t, h, "main") != "s3cr3t" {
		t.Error("the credential was not stored")
	}

	// A second store of the same name must not replace the first one's credential.
	expect(t, do("POST", "/stores", strings.Replace(mainStore, "s3cr3t", "other", 1)), 409, "already exists")
	if credentialOf(t, h, "main") != "s3cr3t" {
		t.Error("a refused store overwrote the credential")
	}

	// Kept when left blank, but never sent to a different server.
	same := strings.Replace(mainStore, `"credential":"s3cr3t",`, "", 1)
	expect(t, do("PUT", "/stores/main", same), 200, `"hasCredential":true`)
	expect(t, do("PUT", "/stores/main", strings.Replace(same, "vault.example.com", "evil.example.com", 1)), 400, "again")
	expect(t, do("PUT", "/stores/main", `{"address":"https://vault.example.com","authMethod":"kubernetes","role":"vesta"}`), 200, `"hasCredential":false`)
	if credentialOf(t, h, "main") != "" {
		t.Error("an unused credential was left behind")
	}
}

func TestStoreSettingsAreChecked(t *testing.T) {
	_, do := storeHandler(t)
	for change, want := range map[[2]string]string{
		{`https://vault.example.com/`, `vault.example.com`}:             "must look like",
		{`https://vault.example.com/`, `https://u:p@vault.example.com`}: "must look like",
		{`https://vault.example.com/`, `https://vault.example.com/v1/`}: "/v1",
		{`"authMethod":"token"`, `"authMethod":"magic"`}:                "how to sign in",
		{`"authMethod":"token"`, `"authMethod":"approle"`}:              "role ID",
		{`"credential":"s3cr3t",`, ``}:                                  "enter the token",
		{`"name":"main"`, `"name":"Main Store"`}:                        "name may have",
		{`apps/{project}`, `apps/../{project}`}:                         "not a valid path",
		{`"name"`, `"refreshSeconds":5,"name"`}:                         "30 seconds",
		{`"name"`, `"caBundle":"nonsense","name"`}:                      "PEM",
	} {
		expect(t, do("POST", "/stores", strings.Replace(mainStore, change[0], change[1], 1)), 400, want)
	}
}

func TestSharedSecretFromAStore(t *testing.T) {
	h, do := storeHandler(t)
	do("POST", "/stores", mainStore)
	expect(t, do("GET", "/projects/shop/stores", ""), 200, `"pathPrefix":"apps/shop"`)
	expect(t, do("GET", "/projects/bank/stores", ""), 200, `"items":[]`)

	body := `{"name":"db","external":{"store":"main","path":"/{environment}/db","keys":[{"remoteKey":"pass","localKey":"DB_PASS"},{"remoteKey":"USER"}]}}`
	expect(t, do("POST", "/projects/bank/shared", body), 400, "no secret store")
	expect(t, do("POST", "/projects/shop/shared", strings.Replace(body, "/{environment}/", "../", 1)), 400, "not a valid path")
	expect(t, do("POST", "/projects/shop/shared", strings.Replace(body, "DB_PASS", "USER", 1)), 400, "two values")
	expect(t, do("POST", "/projects/shop/shared", `{"name":"db"}`), 400, "either values or a secret store")
	expect(t, do("POST", "/projects/shop/shared", body), 201, `"environments":["dev","prod"]`)

	stored, err := h.K8s.GetResource(context.Background(), k8s.VestaSecretGVR, "shop-prod", "db")
	if err != nil {
		t.Fatal(err)
	}
	if path := at(t, stored.Object, "spec", "externalSecret", "path"); path != "{environment}/db" {
		t.Errorf("path = %v", path)
	}
	expect(t, do("GET", "/projects/shop/shared", ""), 200, `"store":"main"`)

	// An environment nothing was deployed to yet has no namespace, and one that is not the
	// project's must not get one.
	if _, err := h.K8s.Clientset.CoreV1().Namespaces().Get(context.Background(), "shop-prod", metav1.GetOptions{}); err != nil {
		t.Error("no namespace was made for the secret")
	}
	expect(t, do("POST", "/projects/shop/shared", `{"name":"y","environments":["nope"],"data":{"A":"b"}}`), 400, "no environment")

	// Vesta holds none of these values, so writing one would appear to work and do nothing.
	expect(t, do("PUT", "/projects/shop/shared/db", `{"data":{"A":"b"}}`), 409, "change them there")
	expect(t, do("PUT", "/secrets/db?namespace=shop-prod", `{"data":{"A":"b"}}`), 409, "change them there")
	expect(t, do("POST", "/projects/shop/shared", `{"name":"db","data":{"A":"b"}}`), 409, "already exists")
	expect(t, do("PUT", "/projects/shop/shared/db", `{"external":{"store":"main","path":"new"}}`), 200, "updated")
	stored, _ = h.K8s.GetResource(context.Background(), k8s.VestaSecretGVR, "shop-prod", "db")
	if path := at(t, stored.Object, "spec", "externalSecret", "path"); path != "new" {
		t.Errorf("path = %v", path)
	}

	// A secret Vesta does hold keeps its values.
	expect(t, do("POST", "/projects/shop/shared", `{"name":"own","data":{"A":"b"}}`), 201, "own")
	expect(t, do("PUT", "/projects/shop/shared/own", `{"external":{"store":"main","path":"new"}}`), 409, "Create a new one")
	expect(t, do("GET", "/projects/shop/shared/own/reveal", ""), 200, `"A":"b"`)

	// Values are read from where the operator puts them, one environment at a time.
	for env, v := range map[string]string{"dev": "d", "prod": "p"} {
		_, _ = h.K8s.Clientset.CoreV1().Secrets("shop-"+env).Create(context.Background(),
			&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "db"}, Data: map[string][]byte{"K": []byte(v)}}, metav1.CreateOptions{})
	}
	expect(t, do("GET", "/projects/shop/shared/db/reveal?environment=prod", ""), 200, `"K":"p"`)
	expect(t, do("GET", "/projects/shop/shared/db/reveal?environment=dev", ""), 200, `"K":"d"`)

	expect(t, do("POST", "/projects/shop/shared/own/sync", ""), 404, "secret store")
	expect(t, do("POST", "/projects/shop/shared/db/sync", ""), 202, "syncing")
	stored, _ = h.K8s.GetResource(context.Background(), k8s.VestaSecretGVR, "shop-dev", "db")
	if stored.GetAnnotations()[syncRequestAnnotation] == "" {
		t.Error("no sync was requested")
	}

	expect(t, do("DELETE", "/stores/main", ""), 409, "shop-dev/db, shop-prod/db")
	if credentialOf(t, h, "main") == "" {
		t.Error("a refused delete removed the credential")
	}
}

// The API and the operator are separate modules that agree on two names.
func TestStoreNamesMatchTheOperator(t *testing.T) {
	src, err := os.ReadFile("../../../operator/controllers/secretstore.go")
	if err != nil {
		t.Skip(err)
	}
	for _, name := range []string{syncRequestAnnotation, storeCredentialKey} {
		if !strings.Contains(string(src), `"`+name+`"`) {
			t.Errorf("the operator does not use %q", name)
		}
	}
}

// A moved project keeps where its values are, carries none of them, and gains no access by
// arriving: the operator still checks the store of that name.
func TestMovingAProjectCarriesThePathNotTheValues(t *testing.T) {
	h, do := storeHandler(t)
	do("POST", "/stores", mainStore)
	expect(t, do("POST", "/projects/shop/shared", `{"name":"db","external":{"store":"main","path":"{environment}/db"}}`), 201, "db")
	_, _ = h.K8s.Clientset.CoreV1().Secrets("shop-dev").Create(context.Background(),
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "db"}, Data: map[string][]byte{"K": []byte("s3cr3t-value")}}, metav1.CreateOptions{})

	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("GET", "/", nil)
	shared := h.collectSharedSecrets(c, "shop")
	raw, _ := json.Marshal(shared)
	if len(shared) != 1 || strings.Contains(string(raw), "s3cr3t-value") {
		t.Fatalf("exported %s", raw)
	}
	payload := &bundle.Payload{SharedSecrets: shared}
	payload.Project.Name = "shop"
	if _, err := h.applyPayload(c, payload, "moved"); err != nil {
		t.Fatal(err)
	}
	moved, err := h.K8s.GetResource(context.Background(), k8s.VestaSecretGVR, "moved-prod", "db")
	if err != nil {
		t.Fatal(err)
	}
	if got := at(t, moved.Object, "spec", "externalSecret", "path"); got != "{environment}/db" {
		t.Errorf("path = %v", got)
	}
	if _, hasData := moved.Object["spec"].(map[string]interface{})["data"]; hasData {
		t.Error("the moved secret claims to hold values")
	}
}
