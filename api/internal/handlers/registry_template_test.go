package handlers

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"kubernetes.getvesta.sh/api/internal/k8s"
)

// fakeAPI stores whatever is posted to it, keyed by "namespace/resource/name".
type fakeAPI struct {
	objects map[string]map[string]interface{}
	failOn  string // resource whose creation is refused
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	parts := strings.Split(r.URL.Path[strings.Index(r.URL.Path, "/namespaces/")+len("/namespaces/"):], "/")
	key := strings.Join(parts, "/")
	fail := func(code int, reason string) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(obj{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": reason, "code": code})
	}
	switch r.Method {
	case http.MethodPost, http.MethodPut:
		var o map[string]interface{}
		body, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(body, &o); err != nil {
			fail(http.StatusBadRequest, "BadRequest")
			return
		}
		if r.Method == http.MethodPost {
			key += "/" + o["metadata"].(map[string]interface{})["name"].(string)
			if parts[1] == f.failOn {
				fail(http.StatusForbidden, "Forbidden")
				return
			}
			if f.objects[key] != nil {
				fail(http.StatusConflict, "AlreadyExists")
				return
			}
		}
		f.objects[key] = o
		_ = json.NewEncoder(w).Encode(o)
	case http.MethodDelete:
		delete(f.objects, key)
		io.WriteString(w, `{"kind":"Status","apiVersion":"v1","status":"Success"}`)
	default:
		if key == "vesta-system/vestaprojects/shop" || key == "vesta-system/vestaprojects/bank" {
			// The projects the tests deploy into. Not stored, so they do not count as created.
			_ = json.NewEncoder(w).Encode(obj{"kind": "VestaProject", "apiVersion": "v1", "metadata": obj{"name": parts[2]}})
			return
		}
		if f.objects[key] == nil {
			fail(http.StatusNotFound, "NotFound")
			return
		}
		_ = json.NewEncoder(w).Encode(f.objects[key])
	}
}

func deployTemplate(t *testing.T, api *fakeAPI, role, id, body string) *httptest.ResponseRecorder {
	t.Helper()
	return appRequest(fakeAPIHandler(t, api), role, "u1", "POST", "/templates/"+id+"/deploy", body)
}

func fakeAPIHandler(t *testing.T, api *fakeAPI) *Handler {
	t.Helper()
	if api.objects == nil {
		api.objects = map[string]map[string]interface{}{}
	}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	cfg := &rest.Config{Host: srv.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json", AcceptContentTypes: "application/json"}}
	h := newEnvHandler(t)
	h.K8s = &k8s.Client{Dynamic: dynamic.NewForConfigOrDie(cfg), Clientset: kubernetes.NewForConfigOrDie(cfg)}
	return h
}

// at walks nested maps and slices, as decoded from JSON.
func at(t *testing.T, v interface{}, path ...interface{}) interface{} {
	t.Helper()
	for _, p := range path {
		switch p := p.(type) {
		case string:
			m, _ := v.(map[string]interface{})
			v = m[p]
		case int:
			l, _ := v.([]interface{})
			if p >= len(l) {
				t.Fatalf("no element %d at %v", p, path)
			}
			v = l[p]
		}
	}
	return v
}

const registryBody = `{"project":"shop","name":"images","environments":["prod"],"domain":" Registry.Example.com ","clusterIssuer":"letsencrypt"}`

func TestRegistryTemplateCreatesARegistryAndItsCredential(t *testing.T) {
	// A secret left by a deleted app of the same name must not keep its old login.
	api := &fakeAPI{objects: map[string]map[string]interface{}{
		"shop-prod/vestasecrets/images-secrets": {"kind": "VestaSecret", "apiVersion": "v1", "metadata": obj{"name": "images-secrets", "resourceVersion": "7"}, "spec": obj{"data": obj{"HTPASSWD": "old"}}},
	}}
	w := deployTemplate(t, api, "admin", "registry", registryBody)
	if w.Code != http.StatusCreated {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var resp map[string]interface{}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)

	// The login handed back, the one the registry accepts and the one stored must agree.
	password := at(t, resp, "registry", "password").(string)
	htpasswd := at(t, api.objects["shop-prod/vestasecrets/images-secrets"], "spec", "data", "HTPASSWD").(string)
	user, hash, _ := strings.Cut(htpasswd, ":")
	if user != "vesta" || bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
		t.Errorf("the registry would refuse its own credential: %q", htpasswd)
	}

	cred := api.objects["vesta-system/vestasecrets/images-credentials"]
	want := map[string]interface{}{
		"type": "kubernetes.io/dockerconfigjson", "scope": "project", "project": "shop",
		"dockerConfig": map[string]interface{}{"registry": "registry.example.com", "username": "vesta", "flavor": "generic-v2",
			"passwordSecretRef": map[string]interface{}{"name": "vesta-registry-images-credentials", "key": "password"}},
	}
	if !reflect.DeepEqual(cred["spec"], want) {
		t.Errorf("credential spec %v, want %v", cred["spec"], want)
	}
	if api.objects["vesta-system/secrets/vesta-registry-images-credentials"] == nil {
		t.Error("the password was not stored")
	}

	app := api.objects["vesta-system/vestaapps/images"]
	ing := at(t, app, "spec", "environments", 0, "ingress")
	if at(t, ing, "domains", 0) != "registry.example.com" || at(t, ing, "tls") != true || at(t, ing, "clusterIssuer") != "letsencrypt" {
		t.Errorf("ingress %v", ing)
	}
	if got := at(t, app, "spec", "runtime", "volumes", 0, "persistentVolumeClaim", "size"); got != "20Gi" {
		t.Errorf("volume size %v", got)
	}
	for key, o := range api.objects {
		if raw, _ := json.Marshal(o); !strings.Contains(key, "/secrets/") && strings.Contains(string(raw), password) {
			t.Errorf("%s holds the password in plain text", key)
		}
	}
}

func TestRegistryTemplateRefusesWithoutCreatingAnything(t *testing.T) {
	body := func(old, new string) string { return strings.Replace(registryBody, old, new, 1) }
	for name, tc := range map[string]struct {
		role, body string
		code       int
	}{
		"no hostname":           {"admin", body(" Registry.Example.com ", ""), 400},
		"a URL":                 {"admin", body(" Registry.Example.com ", "https://registry.example.com"), 400},
		"an in-cluster name":    {"admin", body(" Registry.Example.com ", "registry"), 400},
		"no environment":        {"admin", body(`["prod"]`, `[]`), 400},
		"several environments":  {"admin", body(`["prod"]`, `["dev","prod"]`), 400},
		"an unusable name":      {"admin", body("images", "My Images"), 400},
		"no right to its login": {"", registryBody, 403},
	} {
		t.Run(name, func(t *testing.T) {
			api := &fakeAPI{}
			if w := deployTemplate(t, api, tc.role, "registry", tc.body); w.Code != tc.code || len(api.objects) != 0 {
				t.Errorf("%d %s, created %d objects", w.Code, w.Body, len(api.objects))
			}
		})
	}
}

func TestRegistryTemplateKeepsWhatAlreadyExists(t *testing.T) {
	for _, key := range []string{"vesta-system/vestaapps/images", "vesta-system/vestasecrets/images-credentials"} {
		api := &fakeAPI{objects: map[string]map[string]interface{}{key: {"kind": "Thing", "apiVersion": "v1", "metadata": obj{"name": "x"}}}}
		if w := deployTemplate(t, api, "admin", "registry", registryBody); w.Code != http.StatusConflict || len(api.objects) != 1 {
			t.Errorf("%s exists: %d %s, %d objects", key, w.Code, w.Body, len(api.objects))
		}
	}
}

func TestRegistryCredentialIsRemovedWhenTheAppCannotBeCreated(t *testing.T) {
	api := &fakeAPI{failOn: "vestaapps"}
	if w := deployTemplate(t, api, "admin", "registry", registryBody); w.Code != http.StatusInternalServerError {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	for key := range api.objects {
		if strings.HasPrefix(key, "vesta-system/") {
			t.Errorf("left %s behind", key)
		}
	}
}

func TestOtherTemplatesAreUnchanged(t *testing.T) {
	api := &fakeAPI{}
	if w := deployTemplate(t, api, "developer", "redis", `{"project":"shop","environments":["dev","prod"]}`); w.Code != http.StatusCreated {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	app := api.objects["vesta-system/vestaapps/redis"]
	if got := at(t, app, "spec", "environments"); !reflect.DeepEqual(got, []interface{}{
		map[string]interface{}{"name": "dev", "replicas": 1.0}, map[string]interface{}{"name": "prod", "replicas": 1.0}}) {
		t.Errorf("environments %v", got)
	}
	if got := at(t, app, "spec", "runtime", "volumes", 0, "persistentVolumeClaim", "size"); got != "1Gi" {
		t.Errorf("volume size %v", got)
	}
}

func TestRabbitMQTemplateClosesItsCookieFile(t *testing.T) {
	api := &fakeAPI{}
	if w := deployTemplate(t, api, "developer", "rabbitmq", `{"project":"shop","environments":["dev"]}`); w.Code != http.StatusCreated {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	runtime := at(t, api.objects["vesta-system/vestaapps/rabbitmq"], "spec", "runtime").(map[string]interface{})
	if runtime["command"] != rabbitmqCommand {
		t.Errorf("command %v", runtime["command"])
	}
	// With arguments the command would not run in a shell.
	if args, set := runtime["args"]; set {
		t.Errorf("args %v", args)
	}
}
