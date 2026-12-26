package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"kubernetes.getvesta.sh/api/internal/db"
	"kubernetes.getvesta.sh/api/internal/k8s"
)

func storedSecret(t *testing.T, namespace, name, labels, spec string) runtime.Object {
	t.Helper()
	o := &unstructured.Unstructured{}
	if err := o.UnmarshalJSON([]byte(fmt.Sprintf(`{"apiVersion": "kubernetes.getvesta.sh/v1alpha1", "kind": "VestaSecret",
		"metadata": {"name": %q, "namespace": %q, "labels": {%s}}, "spec": {%s}}`, name, namespace, labels, spec))); err != nil {
		t.Fatal(err)
	}
	return o
}

func accessHandler(t *testing.T) *Handler {
	t.Helper()
	of := func(project string) string { return `"kubernetes.getvesta.sh/project": "` + project + `"` }
	registry := `"kubernetes.getvesta.sh/type": "registry"`
	h := newEnvHandler(t,
		storedSecret(t, "shop-dev", "web-secrets", of("shop"), `"type": "Opaque", "app": "web", "data": {"A": "dev"}`),
		storedSecret(t, "shop-prod", "web-secrets", of("shop"), `"type": "Opaque", "app": "web", "data": {"A": "prod"}`),
		storedSecret(t, "bank-prod", "vault-secrets", of("bank"), `"type": "Opaque", "app": "vault", "data": {"A": "bank"}`),
		storedSecret(t, "shop-prod", "common", of("shop")+`, "kubernetes.getvesta.sh/shared": "true"`, `"type": "Opaque", "data": {"A": "s"}`),
		// Claims to be shop's while living in bank's namespace.
		storedSecret(t, "bank-prod", "posing", of("shop"), `"type": "Opaque", "data": {"A": "x"}`),
		storedSecret(t, "vesta-system", "ghcr", registry, `"type": "kubernetes.io/dockerconfigjson"`),
		storedSecret(t, "vesta-system", "bank-registry", registry, `"type": "kubernetes.io/dockerconfigjson", "scope": "project", "project": "bank"`))
	h.K8s.Clientset = k8sfake.NewSimpleClientset()
	return h
}

func asUser(h *Handler, role, userID, method, path, body string) *httptest.ResponseRecorder {
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("role", role); c.Set("userId", userID) })
	r.GET("/secrets", h.ListSecrets)
	r.GET("/secrets/:secretId/reveal", h.RevealSecretValues)
	r.PUT("/secrets/:secretId", h.UpdateSecret)
	r.DELETE("/secrets/:secretId", h.DeleteSecret)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
	return w
}

func listed(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var out struct {
		Items []struct{ Name, Namespace string }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, i := range out.Items {
		names = append(names, i.Namespace+"/"+i.Name)
	}
	sort.Strings(names)
	return strings.Join(names, " ")
}

func valueOf(h *Handler, namespace, name string) string {
	o, err := h.K8s.GetResource(context.Background(), k8s.VestaSecretGVR, namespace, name)
	if err != nil {
		return "gone"
	}
	v, _, _ := unstructured.NestedString(o.Object, "spec", "data", "A")
	return v
}

// Every environment of an app has a secret of the same name, and the first match used to be
// taken: deleting prod's could delete dev's.
func TestASecretNameInSeveralEnvironmentsMustBeMadeClear(t *testing.T) {
	h := accessHandler(t)
	for _, w := range []*httptest.ResponseRecorder{
		asUser(h, "admin", "u", "DELETE", "/secrets/web-secrets", ""),
		asUser(h, "admin", "u", "PUT", "/secrets/web-secrets", `{"data":{"A":"new"}}`),
		asUser(h, "admin", "u", "GET", "/secrets/web-secrets/reveal", ""),
	} {
		expect(t, w, 409, "shop-dev, shop-prod")
	}
	expect(t, asUser(h, "admin", "u", "PUT", "/secrets/web-secrets?namespace=shop-prod", `{"data":{"A":"new"}}`), 200, "updated")
	expect(t, asUser(h, "admin", "u", "GET", "/secrets/web-secrets/reveal?namespace=shop-prod", ""), 200, `"A":"new"`)
	expect(t, asUser(h, "admin", "u", "DELETE", "/secrets/web-secrets?namespace=shop-prod", ""), 204, "")
	if dev, prod := valueOf(h, "shop-dev", "web-secrets"), valueOf(h, "shop-prod", "web-secrets"); dev != "dev" || prod != "gone" {
		t.Errorf("dev=%s prod=%s", dev, prod)
	}
	// Now only one is left, so its name is enough, as it always was.
	expect(t, asUser(h, "admin", "u", "DELETE", "/secrets/web-secrets", ""), 204, "")
}

// Until per-project permissions are turned on, a developer may work in every project.
func TestDevelopersKeepAccessWithoutProjectPermissions(t *testing.T) {
	h := accessHandler(t)
	expect(t, asUser(h, "developer", "u", "PUT", "/secrets/vault-secrets", `{"data":{"A":"new"}}`), 200, "updated")
	expect(t, asUser(h, "", "", "PUT", "/secrets/vault-secrets", `{"data":{"A":"x"}}`), 404, "not found")
}

func TestSecretsRoutesFollowProjectPermissions(t *testing.T) {
	dsn := os.Getenv("VESTA_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("VESTA_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	database, err := db.New(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if err := database.SetSetting(ctx, db.SettingRBACEnforcement, "true", ""); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = database.DeleteSetting(ctx, db.SettingRBACEnforcement) }()

	user := func(name string) string {
		id := fmt.Sprintf("%s-%d", name, time.Now().UnixNano())
		u, err := database.CreateUser(ctx, id+"@example.com", id, "Passw0rd-test", name, "developer")
		if err != nil {
			t.Fatal(err)
		}
		return u.ID
	}
	member, viewer, devOnly, stranger := user("member"), user("viewer"), user("devonly"), user("stranger")
	for _, err := range []error{
		database.AddProjectMember(ctx, "shop", member, "maintainer"),
		database.AddProjectMember(ctx, "shop", viewer, "viewer"),
		database.AddProjectMember(ctx, "shop", devOnly, "viewer"),
		database.SetProjectEnvRole(ctx, "shop", "dev", devOnly, "maintainer"),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}

	h := accessHandler(t)
	h.DB = database
	for id, want := range map[string]string{
		member:   "shop-dev/web-secrets shop-prod/common shop-prod/web-secrets vesta-system/ghcr",
		viewer:   "vesta-system/ghcr",
		devOnly:  "shop-dev/web-secrets vesta-system/ghcr",
		stranger: "vesta-system/ghcr",
	} {
		if got := listed(t, asUser(h, "developer", id, "GET", "/secrets", "")); got != want {
			t.Errorf("listed %s, want %s", got, want)
		}
	}

	// The same answer as for a secret that does not exist.
	missing := asUser(h, "developer", stranger, "DELETE", "/secrets/nothing", "").Body.String()
	for _, try := range []struct{ id, path string }{
		{stranger, "/secrets/web-secrets?namespace=shop-prod"}, {viewer, "/secrets/web-secrets?namespace=shop-prod"},
		{devOnly, "/secrets/web-secrets?namespace=shop-prod"}, {devOnly, "/secrets/common"},
		{member, "/secrets/vault-secrets"}, {member, "/secrets/posing"}, {member, "/secrets/bank-registry"},
	} {
		for _, method := range []string{"PUT", "DELETE"} {
			w := asUser(h, "developer", try.id, method, try.path, `{"data":{"A":"stolen"}}`)
			if w.Code != 404 || w.Body.String() != missing {
				t.Errorf("%s %s: %d %s", method, try.path, w.Code, w.Body)
			}
		}
	}
	expect(t, asUser(h, "developer", member, "GET", "/secrets/web-secrets/reveal?namespace=shop-prod", ""), 403, "permissions")

	// Only dev's copy is within reach, so the name alone is clear.
	expect(t, asUser(h, "developer", devOnly, "PUT", "/secrets/web-secrets", `{"data":{"A":"mine"}}`), 200, "updated")
	if dev, prod := valueOf(h, "shop-dev", "web-secrets"), valueOf(h, "shop-prod", "web-secrets"); dev != "mine" || prod != "prod" {
		t.Errorf("dev=%s prod=%s", dev, prod)
	}
	expect(t, asUser(h, "developer", member, "DELETE", "/secrets/common", ""), 204, "")
	if got := listed(t, asUser(h, "admin", stranger, "GET", "/secrets", "")); strings.Count(got, "/") != 6 {
		t.Errorf("an admin sees %s", got)
	}
}
