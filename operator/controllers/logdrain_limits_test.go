package controllers

import (
	"context"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	vestav1alpha1 "kubernetes.getvesta.sh/operator/api/v1alpha1"
)

// No namespaces is also how a drain without limits looks.
func TestDrainForAProjectWithNoEnvironmentsShipsNothing(t *testing.T) {
	d := httpDrain("empty", func(s *vestav1alpha1.VestaLogDrainSpec) { s.Projects = []string{"shop"} })
	if got := matchFor(DrainTarget{Drain: d}); got != matchNothing {
		t.Errorf("matches %q", got)
	}
}

func TestDrainTextCannotAddConfiguration(t *testing.T) {
	for name, change := range map[string]func(*vestav1alpha1.VestaLogDrainSpec){
		"section":    func(s *vestav1alpha1.VestaLogDrainSpec) { s.HTTP.Format = "json\n[OUTPUT]" },
		"header":     func(s *vestav1alpha1.VestaLogDrainSpec) { s.HTTP.Headers = map[string]string{"A": "1\n[OUTPUT]"} },
		"credential": func(s *vestav1alpha1.VestaLogDrainSpec) { s.HTTP.URI = "https://x/${VESTA_DRAIN_BANK_AUTH}" },
		"wildcard":   func(s *vestav1alpha1.VestaLogDrainSpec) { s.App = "*" },
	} {
		if out, err := renderOutput(DrainTarget{Drain: httpDrain("d", change), Namespaces: []string{"shop-dev"}}); err == nil {
			t.Errorf("%s: rendered %s", name, out)
		}
	}
	out, err := renderOutput(DrainTarget{Drain: httpDrain("d", func(s *vestav1alpha1.VestaLogDrainSpec) { s.Description = "two\nlines" })})
	if err != nil || strings.Contains(out, "two") {
		t.Errorf("a description is only for people: %v %s", err, out)
	}
}

// With an app left out, the drain lists what remains. "shop-extra" is not part of "shop".
func TestDrainWithAnExclusionStaysInItsProject(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := vestav1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	// The one record called dev belongs to somebody else, as it does for most projects.
	b := fake.NewClientBuilder().WithScheme(scheme).WithObjects(&vestav1alpha1.VestaEnvironment{ObjectMeta: metav1.ObjectMeta{
		Name: "dev", Namespace: "vesta-system", Labels: map[string]string{"kubernetes.getvesta.sh/project": "shop-extra"}}})
	for _, project := range []string{"shop", "shop-extra"} {
		p := &vestav1alpha1.VestaProject{ObjectMeta: metav1.ObjectMeta{Name: project, Namespace: "vesta-system"}}
		p.Spec.Environments = []vestav1alpha1.ProjectEnvironment{{Name: "dev"}}
		b = b.WithObjects(p)
		for _, name := range []string{"api", "noisy"} {
			a := &vestav1alpha1.VestaApp{ObjectMeta: metav1.ObjectMeta{Name: project + "-" + name, Namespace: "vesta-system"}}
			a.Spec.Project, a.Spec.Environments = project, []vestav1alpha1.AppEnvironmentConfig{{Name: "dev"}}
			b = b.WithObjects(a)
		}
	}
	d := httpDrain("d", func(s *vestav1alpha1.VestaLogDrainSpec) { s.Project, s.ExcludeApps = "shop", []string{"shop-noisy"} })
	targets, bad, err := (&VestaLogDrainReconciler{Client: b.Build()}).resolveTargets(context.Background(), []vestav1alpha1.VestaLogDrain{d})
	if err != nil || len(bad) > 0 || len(targets) != 1 {
		t.Fatalf("%v %v %v", targets, bad, err)
	}
	if !slices.Equal(targets[0].Namespaces, []string{"shop-dev"}) {
		t.Errorf("reads from %v", targets[0].Namespaces)
	}
	if !slices.Contains(targets[0].IncludedApps, "shop-dev/shop-api") || strings.Contains(strings.Join(targets[0].IncludedApps, " "), "extra") {
		t.Errorf("covers %v", targets[0].IncludedApps)
	}
}
