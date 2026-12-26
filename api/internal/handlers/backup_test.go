package handlers

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"kubernetes.getvesta.sh/api/internal/bundle"
	"kubernetes.getvesta.sh/api/internal/db"
	"kubernetes.getvesta.sh/api/internal/k8s"
)

const vestaV1 = "kubernetes.getvesta.sh/v1alpha1"

func backupHandler(database *db.DB, objects ...runtime.Object) *Handler {
	kinds := map[schema.GroupVersionResource]string{}
	for _, k := range backupKinds {
		kinds[k.gvr] = k.kind + "List"
	}
	return &Handler{DB: database, K8s: &k8s.Client{
		Dynamic:   dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), kinds, objects...),
		Clientset: fake.NewSimpleClientset(),
	}}
}

func labelled(o *unstructured.Unstructured, kv ...string) *unstructured.Unstructured {
	labels := map[string]string{}
	for i := 0; i < len(kv); i += 2 {
		labels[kv[i]] = kv[i+1]
	}
	o.SetLabels(labels)
	return o
}

func secretObj(ns, name, kind string, kv ...string) *unstructured.Unstructured {
	return labelled(clusterObj("v1", "Secret", ns, name, obj{"type": kind, "data": obj{"k": "djE="}}), kv...)
}

func oldCluster() []runtime.Object {
	app := clusterObj(vestaV1, "VestaApp", "vesta-system", "web", obj{
		"spec":   obj{"project": "shop", "runtime": obj{"port": int64(8080)}, "environments": []interface{}{obj{"name": "prod"}, obj{"name": "app-only"}}},
		"status": obj{"phase": "Running", "deploymentHistory": []interface{}{obj{"version": int64(3), "image": "web:3"}}}})
	app.SetResourceVersion("77")
	app.SetUID("u")
	app.SetFinalizers([]string{"kubernetes.getvesta.sh/x"})
	derived := secretObj("shop-prod", "web-secrets", "Opaque", "app.kubernetes.io/managed-by", "vesta-operator")
	owned := secretObj("shop-prod", "someones", "Opaque")
	owned.SetOwnerReferences([]metav1.OwnerReference{{Kind: "StatefulSet", Name: "x"}})
	return []runtime.Object{
		app,
		clusterObj(vestaV1, "VestaApp", "vesta-system", "off", obj{"spec": obj{"project": "shop", "desiredState": "stopped"}}),
		clusterObj(vestaV1, "VestaApp", "vesta-system", "dozing", obj{"spec": obj{"project": "shop", "desiredState": "sleeping"}}),
		clusterObj(vestaV1, "VestaProject", "vesta-system", "shop", obj{"spec": obj{"environments": []interface{}{obj{"name": "prod"}}}}),
		clusterObj(vestaV1, "VestaAddon", "vesta-system", "shopdb", obj{"spec": obj{"project": "shop"}}),
		clusterObj(vestaV1, "VestaSecret", "shop-prod", "web-secrets", obj{"spec": obj{"type": "Opaque", "data": obj{"A": "1"}}}),
		clusterObj(vestaV1, "VestaConfig", "", "vesta", obj{"spec": obj{"domain": "old.test", "cost": obj{"cpu": int64(2)}}}),
		labelled(clusterObj("cert-manager.io/v1", "ClusterIssuer", "", "le", obj{"spec": obj{}}), "app.kubernetes.io/managed-by", "vesta", "kubernetes.getvesta.sh/component", "cert-provider"),
		clusterObj("cert-manager.io/v1", "ClusterIssuer", "", "handmade", obj{"spec": obj{}}),
		clusterObj("v1", "ConfigMap", "shop-prod", "web-envvars", obj{"data": obj{"LOG": "info"}}),
		clusterObj("v1", "ConfigMap", "shop-prod", "kube-root-ca.crt", obj{"data": obj{}}),
		// Wanted.
		secretObj("vesta-system", "vesta-git-1", "Opaque"),
		secretObj("vesta-system", "mw-users", "Opaque", "app.kubernetes.io/managed-by", "vesta-api"),
		secretObj("cert-manager", "vesta-ssl-le", "Opaque"),
		secretObj("shop-prod", "shopdb-credentials", "Opaque", "app.kubernetes.io/managed-by", "vesta-operator", "app.kubernetes.io/component", "addon"),
		secretObj("shop-prod", "web-prod-tls", "kubernetes.io/tls"),
		secretObj("shop-app-only", "by-hand", "Opaque"),
		// Not wanted.
		derived, owned,
		secretObj("vesta-system", "vesta-api-jwt", "Opaque", "app.kubernetes.io/managed-by", "Helm"),
		secretObj("shop-prod", "sa", "kubernetes.io/service-account-token"),
		secretObj("shop-prod", "web-prod-tls-x", "Opaque", "cert-manager.io/next-private-key", "true"),
		secretObj("elsewhere", "private", "Opaque"),
	}
}

func names(objects []unstructured.Unstructured) string {
	var out []string
	for _, o := range objects {
		out = append(out, strings.TrimPrefix(o.GetKind(), "Vesta")+":"+o.GetName())
	}
	return strings.Join(out, " ")
}

func TestBackupTakesWhatNothingElseWouldRecreate(t *testing.T) {
	got, err := backupHandler(nil, oldCluster()...).collectObjects(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	const want = "Secret:mw-users Secret:vesta-git-1 Secret:vesta-ssl-le Secret:by-hand Secret:shopdb-credentials Secret:web-prod-tls " +
		"ConfigMap:web-envvars ClusterIssuer:le Config:vesta Project:shop Secret:web-secrets Addon:shopdb App:dozing App:off App:web"
	if names(got) != want {
		t.Errorf("got  %s\nwant %s", names(got), want)
	}
}

func TestBackupRefusesWhatVestaWouldNotWrite(t *testing.T) {
	h := backupHandler(nil)
	project := clusterObj(vestaV1, "VestaProject", "vesta-system", "kube", obj{"spec": obj{"environments": []interface{}{obj{"name": "system"}, obj{"name": "ok"}}}})
	for name, o := range map[string]*unstructured.Unstructured{
		"system namespace":      secretObj("kube-system", "x", "Opaque"),
		"unrelated namespace":   secretObj("elsewhere", "x", "Opaque"),
		"service account token": secretObj("kube-ok", "x", "kubernetes.io/service-account-token"),
		"chart secret":          secretObj("vesta-system", "vesta-api-jwt", "Opaque"),
		"other kind":            clusterObj("rbac.authorization.k8s.io/v1", "ClusterRoleBinding", "", "x", nil),
		"same kind, other api":  clusterObj("evil.test/v1", "VestaApp", "vesta-system", "x", nil),
		"vesta kind elsewhere":  clusterObj(vestaV1, "VestaSecret", "default", "x", nil),
	} {
		a, _ := project.MarshalJSON()
		b, _ := o.MarshalJSON()
		if _, err := h.checkBackupObjects([]json.RawMessage{a, b}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	good, _ := secretObj("kube-ok", "x", "Opaque").MarshalJSON()
	a, _ := project.MarshalJSON()
	if _, err := h.checkBackupObjects([]json.RawMessage{a, good}); err != nil {
		t.Error(err)
	}
}

// freshDB creates an empty database next to the test one.
func freshDB(t *testing.T, suffix string) *db.DB {
	t.Helper()
	base := os.Getenv("VESTA_TEST_DATABASE_URL")
	if base == "" {
		t.Skip("set VESTA_TEST_DATABASE_URL to run this against a throwaway Postgres")
	}
	admin, err := sql.Open("postgres", base)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("vesta_backup_%d_%s", time.Now().UnixNano(), suffix)
	if _, err := admin.Exec("CREATE DATABASE " + name); err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(base)
	u.Path = "/" + name
	d, err := db.New(u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = d.Close()
		_, _ = admin.Exec("DROP DATABASE " + name)
		_ = admin.Close()
	})
	return d
}

func TestBackupMovesAnInstallation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("VESTA_ENCRYPTION_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	ctx := context.Background()
	oldDB, newDB := freshDB(t, "old"), freshDB(t, "new")
	exec := func(d *db.DB, q string, args ...interface{}) {
		t.Helper()
		if _, err := d.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	one := func(d *db.DB, q string, args ...interface{}) (s string) {
		t.Helper()
		if err := d.QueryRow(q, args...).Scan(&s); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return s
	}

	const ada, bob, team = "11111111-1111-1111-1111-111111111111", "22222222-2222-2222-2222-222222222222", "33333333-3333-3333-3333-333333333333"
	exec(oldDB, `INSERT INTO users (id,email,username,password_hash,role) VALUES ($1,'Ada@x.test','ada','old-hash','admin'),($2,'bob@x.test','bob','bob-hash','developer')`, ada, bob)
	exec(oldDB, `INSERT INTO teams (id,name) VALUES ($1,'core')`, team)
	exec(oldDB, `INSERT INTO team_members (team_id,user_id) VALUES ($1,$2)`, team, ada)
	exec(oldDB, `INSERT INTO api_tokens (user_id,name,token_hash,scopes) VALUES ($1,'ci','hash-1','{deploy,read}')`, ada)
	exec(oldDB, `INSERT INTO project_members (project_id,user_id) VALUES ('shop',$1),('shop',$2)`, ada, bob)
	exec(oldDB, `INSERT INTO alert_rules (project_id,name,metric,operator,threshold) VALUES ('shop','Hot','cpu','>',80.5)`)
	exec(oldDB, `INSERT INTO notification_channels (project_id,name,type,config,events) VALUES ('shop','ops','slack','{"webhookUrl":"https://h"}','{alert.fired}')`)
	exec(oldDB, `INSERT INTO instance_settings (key,value,updated_by) VALUES ('rbac.enforcement','true',$1),('update.latest_version','9','`+ada+`')`, ada)
	exec(oldDB, `INSERT INTO scheduled_deployments (id,app_id,project_id,scheduled_at) VALUES ('later','web','shop',now()+interval '1 day'),('due','web','shop',now()-interval '1 minute')`)
	for _, u := range []string{ada, bob} {
		sealed, err := totpCipher().Encrypt([]byte("totp-"+u), u)
		if err != nil {
			t.Fatal(err)
		}
		exec(oldDB, `INSERT INTO user_mfa_totp (user_id,secret_ciphertext,confirmed_at,last_counter) VALUES ($1,$2,now(),59000000)`, u, sealed)
		exec(oldDB, `INSERT INTO user_webauthn_credentials (user_id,credential_id,public_key) VALUES ($1,$2,'\x00ff')`, u, "cred-"+u)
	}

	call := func(h *Handler, method func(*gin.Context), body interface{}, into interface{}) int {
		t.Helper()
		raw, _ := json.Marshal(body)
		r := gin.New()
		r.POST("/", method)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(raw)))
		if err := json.Unmarshal(w.Body.Bytes(), into); err != nil {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		return w.Code
	}

	var file bundle.BackupFile
	if code := call(backupHandler(oldDB, oldCluster()...), backupHandler(oldDB, oldCluster()...).CreateBackup, obj{"passphrase": "a long passphrase"}, &file); code != 200 {
		t.Fatalf("backup: %d", code)
	}

	// The new installation: a different id for the same admin, and its own settings.
	const newAda = "99999999-9999-9999-9999-999999999999"
	exec(newDB, `INSERT INTO users (id,email,username,password_hash,role) VALUES ($1,'ada@x.test','admin','new-hash','admin')`, newAda)
	target := backupHandler(newDB, clusterObj(vestaV1, "VestaConfig", "", "vesta", obj{"spec": obj{"domain": "new.test"}}))
	request := obj{"passphrase": "a long passphrase", "backup": file, "preview": true}

	var res restoreResult
	if code := call(target, target.RestoreBackup, request, &res); code != 200 || len(res.Failed) > 0 {
		t.Fatalf("preview: %d %+v", code, res)
	}
	if n := one(newDB, `SELECT count(*) FROM users`); n != "1" {
		t.Errorf("the preview added users: %s", n)
	}
	if apps, _ := target.K8s.ListResources(ctx, k8s.VestaAppGVR, "vesta-system", ""); len(apps.Items) != 0 {
		t.Error("the preview created apps")
	}
	preview := res.Items

	request["preview"] = false
	res = restoreResult{}
	if code := call(target, target.RestoreBackup, request, &res); code != 200 || len(res.Failed) > 0 {
		t.Fatalf("restore: %d %+v", code, res)
	}
	if fmt.Sprint(preview) != fmt.Sprint(res.Items) {
		t.Errorf("the preview said %v, the restore did %v", preview, res.Items)
	}
	if res.StoppedApps != 2 {
		t.Errorf("%d apps left stopped", res.StoppedApps)
	}
	if w := strings.Join(res.Warnings, " "); !strings.Contains(w, "shopdb") || !strings.Contains(w, "domain") {
		t.Errorf("warnings %q", w)
	}

	for q, want := range map[string]string{
		`SELECT password_hash FROM users WHERE id='` + newAda + `'`:                               "new-hash",
		`SELECT password_hash FROM users WHERE id='` + bob + `'`:                                  "bob-hash",
		`SELECT count(*) FROM users`:                                                              "2",
		`SELECT user_id||array_to_string(scopes,',') FROM api_tokens WHERE token_hash='hash-1'`:   newAda + "deploy,read",
		`SELECT count(*) FROM project_members WHERE user_id IN ('` + newAda + `','` + bob + `')`:  "2",
		`SELECT user_id FROM team_members`:                                                        newAda,
		`SELECT string_agg(user_id::text,',') FROM user_mfa_totp`:                                 bob,
		`SELECT string_agg(encode(public_key,'hex')||user_id,',') FROM user_webauthn_credentials`: "00ff" + bob,
		`SELECT string_agg(id,',') FROM scheduled_deployments`:                                    "later",
		`SELECT string_agg(key||updated_by,',') FROM instance_settings`:                           "rbac.enforcement" + newAda,
		`SELECT threshold FROM alert_rules`:                                                       "80.5",
		`SELECT config->>'webhookUrl' FROM notification_channels`:                                 "https://h",
	} {
		if got := one(newDB, q); got != want {
			t.Errorf("%s = %q, want %q", q, got, want)
		}
	}
	if s, err := totpCipher().Decrypt(one(newDB, `SELECT secret_ciphertext FROM user_mfa_totp`), bob); err != nil || string(s) != "totp-"+bob {
		t.Errorf("authenticator secret: %q, %v", s, err)
	}

	app := func(name string) *unstructured.Unstructured {
		t.Helper()
		a, err := target.K8s.GetResource(ctx, k8s.VestaAppGVR, "vesta-system", name)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	state := func(name string) string {
		s, _, _ := unstructured.NestedString(app(name).Object, "spec", "desiredState")
		return s + "/" + app(name).GetAnnotations()[awaitingFirstStartAnnotation]
	}
	if got := state("web") + " " + state("dozing") + " " + state("off"); got != "stopped/true stopped/true stopped/" {
		t.Errorf("states %s", got)
	}
	if web := app("web"); web.GetUID() != "" || len(web.GetFinalizers()) > 0 {
		t.Errorf("metadata came along: %v", web.Object["metadata"])
	}
	if history, _, _ := unstructured.NestedSlice(app("web").Object, "status", "deploymentHistory"); len(history) != 1 {
		t.Errorf("deploy history %v", history)
	}
	for _, ns := range []string{"shop-prod", "shop-app-only"} {
		if _, err := target.K8s.Clientset.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{}); err != nil {
			t.Error(err)
		}
	}
	cfg, _ := target.K8s.GetClusterResource(ctx, k8s.VestaConfigGVR, "vesta")
	if domain, _, _ := unstructured.NestedString(cfg.Object, "spec", "domain"); domain != "new.test" {
		t.Errorf("domain overwritten with %q", domain)
	}
	if _, ok, _ := unstructured.NestedMap(cfg.Object, "spec", "cost"); !ok {
		t.Error("the rate card was not restored")
	}

	// Again: nothing new, nothing changed.
	res = restoreResult{}
	call(target, target.RestoreBackup, request, &res)
	for _, i := range res.Items {
		if i.Created != 0 {
			t.Errorf("second restore created %+v", i)
		}
	}
	if res.StoppedApps != 0 || len(res.Failed) > 0 {
		t.Errorf("second restore: %+v", res)
	}

	var started struct{ Started []string }
	call(target, target.StartRestoredApps, nil, &started)
	if got := state("web") + " " + state("dozing") + " " + state("off"); got != "running/ sleeping/ stopped/" || len(started.Started) != 2 {
		t.Errorf("after starting %v: %s", started, got)
	}

	var refused struct{ Message string }
	request["passphrase"] = "another passphrase"
	if code := call(target, target.RestoreBackup, request, &refused); code != 400 || !strings.Contains(refused.Message, "passphrase is wrong") {
		t.Errorf("%d %s", code, refused.Message)
	}
}
