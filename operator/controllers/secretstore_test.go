package controllers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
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

type fakeVault struct {
	*httptest.Server
	values map[string]string // by path, the JSON object stored there
	reads  int
	down   bool
}

func newFakeVault(t *testing.T) *fakeVault {
	v := &fakeVault{values: map[string]string{}}
	v.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v.reads++
		value, ok := v.values[strings.TrimPrefix(r.URL.Path, "/v1/secret/data/")]
		switch {
		case v.down:
			w.WriteHeader(503)
			fmt.Fprint(w, `{"errors":["Vault is sealed"]}`)
		case r.Header.Get("X-Vault-Token") != "tok":
			w.WriteHeader(403)
		case strings.HasSuffix(r.URL.Path, "lookup-self"):
			fmt.Fprint(w, `{"data":{"ttl":0}}`)
		case !ok:
			w.WriteHeader(404)
		default:
			fmt.Fprintf(w, `{"data":{"data":%s}}`, value)
		}
	}))
	t.Cleanup(v.Close)
	return v
}

type storeRig struct {
	t *testing.T
	c client.Client
	r *VestaSecretReconciler
	v *fakeVault
}

func newStoreRig(t *testing.T, change func(*vestav1alpha1.VestaSecretStore, *vestav1alpha1.VestaSecret)) *storeRig {
	t.Helper()
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = vestav1alpha1.AddToScheme(scheme)
	v := newFakeVault(t)
	v.values["apps/shop/prod/db"] = `{"USER":"app","PASS":"one"}`
	store := &vestav1alpha1.VestaSecretStore{
		ObjectMeta: metav1.ObjectMeta{Name: "main", Namespace: "vesta-system"},
		Spec: vestav1alpha1.VestaSecretStoreSpec{Provider: "vault", Projects: []string{"shop"}, PathPrefix: "apps/{project}",
			Vault: &vestav1alpha1.VaultStoreConfig{Address: v.URL,
				Auth: vestav1alpha1.VaultStoreAuth{Method: "token", CredentialRef: &vestav1alpha1.DrainSecretRef{Name: "vesta-store-main"}}}},
	}
	vs := &vestav1alpha1.VestaSecret{
		ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "shop-prod", Generation: 1, UID: "u1"},
		Spec: vestav1alpha1.VestaSecretSpec{Type: "Opaque", Project: "shop",
			ExternalSecret: &vestav1alpha1.ExternalSecretRef{Store: "main", Path: "{environment}/db"}},
	}
	if change != nil {
		change(store, vs)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(store, vs,
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "vesta-store-main", Namespace: "vesta-system"}, Data: map[string][]byte{"credential": []byte("tok")}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: vs.Namespace, Labels: map[string]string{"kubernetes.getvesta.sh/project": "shop"}}}).
		WithStatusSubresource(&vestav1alpha1.VestaSecret{}, &vestav1alpha1.VestaSecretStore{}).Build()
	return &storeRig{t, c, &VestaSecretReconciler{Client: c, Scheme: scheme, Stores: &SecretStores{Client: c, APIReader: c}}, v}
}

func (rig *storeRig) reconcile() ctrl.Result {
	rig.t.Helper()
	list := &vestav1alpha1.VestaSecretList{}
	if err := rig.c.List(context.Background(), list); err != nil {
		rig.t.Fatal(err)
	}
	res, err := rig.r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(&list.Items[0])})
	if err != nil {
		rig.t.Fatal(err)
	}
	return res
}

func (rig *storeRig) state() (*vestav1alpha1.VestaSecret, *corev1.Secret) {
	rig.t.Helper()
	list := &vestav1alpha1.VestaSecretList{}
	if err := rig.c.List(context.Background(), list); err != nil {
		rig.t.Fatal(err)
	}
	vs, secret := &list.Items[0], &corev1.Secret{}
	if err := rig.c.Get(context.Background(), client.ObjectKeyFromObject(vs), secret); client.IgnoreNotFound(err) != nil {
		rig.t.Fatal(err)
	}
	return vs, secret
}

// again makes the next reconcile due, the way the API's "sync now" does.
func (rig *storeRig) again(request string) {
	rig.t.Helper()
	vs, _ := rig.state()
	vs.Annotations = map[string]string{syncRequestAnnotation: request}
	if err := rig.c.Update(context.Background(), vs); err != nil {
		rig.t.Fatal(err)
	}
	rig.reconcile()
}

func TestExternalSecretIsReadAndRefreshed(t *testing.T) {
	rig := newStoreRig(t, nil)
	if res := rig.reconcile(); res.RequeueAfter != defaultStoreRefresh {
		t.Errorf("next read in %v", res.RequeueAfter)
	}
	vs, secret := rig.state()
	if string(secret.Data["PASS"]) != "one" || string(secret.Data["USER"]) != "app" || !vs.Status.Synced {
		t.Fatalf("data=%v status=%+v", secret.Data, vs.Status)
	}
	if !reflect.DeepEqual(vs.Status.Keys, []string{"PASS", "USER"}) {
		t.Errorf("keys = %v", vs.Status.Keys)
	}

	// Writing the status wakes the controller, which must not lead to another read.
	reads := rig.v.reads
	if res := rig.reconcile(); rig.v.reads != reads || res.RequeueAfter <= 0 || res.RequeueAfter > defaultStoreRefresh {
		t.Errorf("read again at once: %d reads, next in %v", rig.v.reads-reads, res.RequeueAfter)
	}

	// An unchanged value must leave the Secret alone, or every refresh restarts the apps.
	rig.again("1")
	if _, same := rig.state(); same.ResourceVersion != secret.ResourceVersion || rig.v.reads != reads+1 {
		t.Errorf("the Secret was rewritten with the same values (%d reads)", rig.v.reads-reads)
	}
	rig.v.values["apps/shop/prod/db"] = `{"USER":"app","PASS":"two"}`
	rig.again("2")
	if _, changed := rig.state(); string(changed.Data["PASS"]) != "two" || changed.ResourceVersion == secret.ResourceVersion {
		t.Errorf("a new value did not arrive: %q", changed.Data["PASS"])
	}
}

func TestAFailedReadKeepsTheLastValues(t *testing.T) {
	break_ := map[string]struct {
		do   func(*storeRig)
		want string
	}{
		"sealed":   {func(r *storeRig) { r.v.down = true }, "sealed"},
		"deleted":  {func(r *storeRig) { delete(r.v.values, "apps/shop/prod/db") }, "nothing is stored"},
		"key gone": {func(r *storeRig) { r.v.values["apps/shop/prod/db"] = `{"USER":"app"}` }, "has no PASS"},
	}
	for name, b := range break_ {
		rig := newStoreRig(t, func(_ *vestav1alpha1.VestaSecretStore, vs *vestav1alpha1.VestaSecret) {
			vs.Spec.ExternalSecret.Keys = []vestav1alpha1.ExternalKeyMapping{{RemoteKey: "PASS", LocalKey: "DB_PASSWORD"}, {RemoteKey: "USER"}}
		})
		rig.reconcile()
		_, before := rig.state()
		if string(before.Data["DB_PASSWORD"]) != "one" || string(before.Data["USER"]) != "app" || len(before.Data) != 2 {
			t.Fatalf("mapped keys: %v", before.Data)
		}
		b.do(rig)
		rig.again("1")
		vs, after := rig.state()
		if !reflect.DeepEqual(before.Data, after.Data) {
			t.Errorf("%s: values changed to %v", name, after.Data)
		}
		if vs.Status.Synced || !strings.Contains(vs.Status.Message, b.want) || vs.Status.LastSyncedAt == "" {
			t.Errorf("%s: %+v", name, vs.Status)
		}
		reads := rig.v.reads
		if res := rig.reconcile(); rig.v.reads != reads || res.RequeueAfter > externalRetry {
			t.Errorf("%s: retried after %d reads, next in %v", name, rig.v.reads-reads, res.RequeueAfter)
		}
	}
}

// Every way a project could reach what is not its own.
func TestAProjectCannotReadOutsideItsShare(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*vestav1alpha1.VestaSecretStore, *vestav1alpha1.VestaSecret)
		want   string
	}{
		"not allowed": {func(s *vestav1alpha1.VestaSecretStore, _ *vestav1alpha1.VestaSecret) {
			s.Spec.Projects = []string{"other"}
		}, "may not use"},
		"nobody allowed": {func(s *vestav1alpha1.VestaSecretStore, _ *vestav1alpha1.VestaSecret) { s.Spec.Projects = nil }, "may not use"},
		"climbing out": {func(_ *vestav1alpha1.VestaSecretStore, v *vestav1alpha1.VestaSecret) {
			v.Spec.ExternalSecret.Path = "../bank/prod/db"
		}, "not a valid path"},
		"posing by name": {func(_ *vestav1alpha1.VestaSecretStore, v *vestav1alpha1.VestaSecret) { v.Spec.Project = "bank" }, "not in an environment"},
		"posing by split": {func(s *vestav1alpha1.VestaSecretStore, v *vestav1alpha1.VestaSecret) {
			s.Spec.AllProjects = true
			v.Spec.Project = "sh"
			v.Namespace = "sh-op-prod"
		}, "not in an environment"},
		"no such store": {func(_ *vestav1alpha1.VestaSecretStore, v *vestav1alpha1.VestaSecret) {
			v.Spec.ExternalSecret.Store = "x"
		}, "no secret store"},
	} {
		rig := newStoreRig(t, c.change)
		rig.reconcile()
		vs, secret := rig.state()
		if rig.v.reads != 0 || len(secret.Data) != 0 || !strings.Contains(vs.Status.Message, c.want) {
			t.Errorf("%s: %d reads, data %v, message %q", name, rig.v.reads, secret.Data, vs.Status.Message)
		}
	}
}

func TestRemotePath(t *testing.T) {
	for in, want := range map[[2]string]string{
		{"", "a/b"}: "a/b", {"/p/", "/a/"}: "p/a", {"apps/{project}/{environment}", "db"}: "apps/shop/prod/db",
		{"", "x/{environment}"}: "x/prod",
	} {
		if got, err := remotePath(in[0], in[1], "shop", "prod"); err != nil || got != want {
			t.Errorf("%v = %q %v, want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "/", "..", "a/../b", "a//b", "./a", "a\nb"} {
		if got, err := remotePath("p", bad, "shop", "prod"); err == nil {
			t.Errorf("%q was accepted as %q", bad, got)
		}
	}
}

func TestWaitSurvivesClockChanges(t *testing.T) {
	now := time.Now()
	vs := &vestav1alpha1.VestaSecret{}
	vs.Status.Synced = true
	for last, want := range map[time.Time]time.Duration{
		now.Add(-time.Hour):       0,
		now.Add(24 * time.Hour):   5 * time.Minute,
		now.Add(-2 * time.Minute): 3 * time.Minute,
	} {
		vs.Status.LastAttemptAt = last.UTC().Format(time.RFC3339Nano)
		if got := externalWait(vs, 5*time.Minute, now); got.Round(time.Second) != want {
			t.Errorf("last attempt %v: wait %v, want %v", last.Sub(now), got, want)
		}
	}
}

func TestStoreCheckReportsWhetherItWorks(t *testing.T) {
	rig := newStoreRig(t, nil)
	r := &VestaSecretStoreReconciler{Client: rig.c, Stores: rig.r.Stores}
	key := client.ObjectKey{Namespace: "vesta-system", Name: "main"}
	check := func() vestav1alpha1.VestaSecretStoreStatus {
		if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: key}); err != nil {
			t.Fatal(err)
		}
		var s vestav1alpha1.VestaSecretStore
		if err := rig.c.Get(context.Background(), key, &s); err != nil {
			t.Fatal(err)
		}
		return s.Status
	}
	if got := check(); !got.Ready || got.Message != "" {
		t.Errorf("%+v", got)
	}
	// A credential replaced in place is picked up without the store object changing.
	cred := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "vesta-store-main", Namespace: "vesta-system"}, Data: map[string][]byte{"credential": []byte("wrong")}}
	if err := rig.c.Update(context.Background(), cred); err != nil {
		t.Fatal(err)
	}
	if got := check(); got.Ready || !strings.Contains(got.Message, "refused the token") {
		t.Errorf("%+v", got)
	}
}

// Both halves of a namespace may contain dashes, so an app in "shop-pre-prod" used to be
// missed when one of its secrets changed, and kept running with the old value.
func TestASecretChangeReachesAppsInDashedEnvironments(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = vestav1alpha1.AddToScheme(scheme)
	app := &vestav1alpha1.VestaApp{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "vesta-system"}, Spec: vestav1alpha1.VestaAppSpec{Project: "shop"}}
	app.Spec.Runtime.Secrets = []vestav1alpha1.SecretBinding{{SecretRef: &vestav1alpha1.SecretRefBinding{Name: "db"}}}
	other := app.DeepCopy()
	other.Name, other.Spec.Project = "elsewhere", "bank"
	r := &VestaAppReconciler{Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(app, other).Build()}
	got := r.mapEnvFromSourceToApps(context.Background(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "shop-pre-prod"}})
	if len(got) != 1 || got[0].Name != "web" {
		t.Errorf("reconciles %v", got)
	}
}

func TestShippedCRDsDeclareSecretStoreFields(t *testing.T) {
	stores := "../../deploy/helm/vesta/crds/kubernetes.getvesta.sh_vestasecretstores.yaml"
	secrets := "../../deploy/helm/vesta/crds/kubernetes.getvesta.sh_vestasecrets.yaml"
	assertStructFieldsDeclared(t, reflect.TypeOf(vestav1alpha1.VestaSecretStoreSpec{}), chartProperties(t, stores, "spec"), "spec")
	assertStructFieldsDeclared(t, reflect.TypeOf(vestav1alpha1.VaultStoreConfig{}), chartProperties(t, stores, "spec", "vault"), "spec.vault")
	assertStructFieldsDeclared(t, reflect.TypeOf(vestav1alpha1.VaultStoreAuth{}), chartProperties(t, stores, "spec", "vault", "auth"), "spec.vault.auth")
	assertStructFieldsDeclared(t, reflect.TypeOf(vestav1alpha1.VestaSecretStoreStatus{}), chartProperties(t, stores, "status"), "status")
	assertStructFieldsDeclared(t, reflect.TypeOf(vestav1alpha1.VestaSecretStatus{}), chartProperties(t, secrets, "status"), "status")
	assertStructFieldsDeclared(t, reflect.TypeOf(vestav1alpha1.ExternalSecretRef{}), chartProperties(t, secrets, "spec", "externalSecret"), "spec.externalSecret")
}
