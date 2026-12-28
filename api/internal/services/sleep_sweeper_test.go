package services

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"kubernetes.getvesta.sh/api/internal/k8s"
)

// Sleeping takes the app down everywhere, so one busy environment keeps it up.
func TestAnAppSleepsOnlyWhenEveryEnvironmentIsIdle(t *testing.T) {
	const idle, busy, unknown = "0", "12", ""
	for name, tc := range map[string]struct {
		traffic map[string]string // environment -> requests, or none measured
		sleeps  bool
		reason  string
	}{
		"idle staging, busy prod":     {map[string]string{"staging": idle, "prod": busy}, false, "prod: 12 requests"},
		"idle prod, unmeasured one":   {map[string]string{"staging": unknown, "prod": idle}, false, "staging: no activity metric"},
		"both idle":                   {map[string]string{"staging": idle, "prod": idle}, true, "no requests for"},
		"only environment, idle":      {map[string]string{"prod": idle}, true, "no requests for"},
		"only environment, busy":      {map[string]string{"prod": busy}, false, "12 requests"},
		"only environment, no metric": {map[string]string{"prod": unknown}, false, "no activity metric"},
	} {
		t.Run(name, func(t *testing.T) {
			prom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				result := ""
				for env, n := range tc.traffic {
					if strings.Contains(r.URL.Query().Get("query"), "shop-"+env) && n != unknown {
						result = fmt.Sprintf(`{"metric":{},"values":[[1,"%s"]]}`, n)
					}
				}
				fmt.Fprintf(w, `{"status":"success","data":{"resultType":"matrix","result":[%s]}}`, result)
			}))
			defer prom.Close()

			var envs []interface{}
			for env := range tc.traffic {
				envs = append(envs, map[string]interface{}{"name": env})
			}
			app := &unstructured.Unstructured{Object: map[string]interface{}{
				"apiVersion": "kubernetes.getvesta.sh/v1alpha1", "kind": "VestaApp",
				"metadata": map[string]interface{}{"name": "web", "namespace": vestaSystemNS},
				"spec": map[string]interface{}{"project": "shop", "environments": envs,
					"sleep": map[string]interface{}{"enabled": true, "autoSleep": true}},
				"status": map[string]interface{}{"scaling": map[string]interface{}{"currentReplicas": int64(1)}},
			}}
			client := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), app)
			s := NewSleepSweeper(nil, &k8s.Client{Dynamic: client})
			s.lastReady["web"] = 1
			for env := range tc.traffic {
				s.lastActive["shop-"+env+"/web"] = time.Now().Add(-2 * time.Hour)
			}

			s.considerApp(context.Background(), app.Object, "web", prom.URL)

			got, err := client.Resource(k8s.VestaAppGVR).Namespace(vestaSystemNS).Get(context.Background(), "web", metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			state, _, _ := unstructured.NestedString(got.Object, "spec", "desiredState")
			if (state == "sleeping") != tc.sleeps {
				t.Errorf("desiredState = %q, want asleep = %v", state, tc.sleeps)
			}
			reason, _, _ := unstructured.NestedString(got.Object, "status", "sleepReason")
			if !strings.Contains(reason, tc.reason) {
				t.Errorf("reason = %q, want %q", reason, tc.reason)
			}
			if len(tc.traffic) == 1 && strings.HasPrefix(reason, "prod:") {
				t.Errorf("reason names the only environment: %q", reason)
			}
		})
	}
}

func TestTheSweeperUsesTheConfiguredPrometheus(t *testing.T) {
	config := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "kubernetes.getvesta.sh/v1alpha1", "kind": "VestaConfig",
		"metadata": map[string]interface{}{"name": "vesta"},
		"spec":     map[string]interface{}{"prometheusUrl": "http://metrics.example:9090"},
	}}
	client := &k8s.Client{
		Dynamic:   dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), config),
		Clientset: k8sfake.NewSimpleClientset(),
	}
	if got := NewSleepSweeper(nil, client).prometheusURL(context.Background()); got != "http://metrics.example:9090" {
		t.Errorf("got %q", got)
	}

	// Without the setting it is still looked for.
	client.Dynamic = dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	client.Clientset = k8sfake.NewSimpleClientset(&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "prometheus-server", Namespace: "monitoring"}})
	if got := NewSleepSweeper(nil, client).prometheusURL(context.Background()); got != "http://prometheus-server.monitoring.svc.cluster.local:80" {
		t.Errorf("got %q", got)
	}
}
