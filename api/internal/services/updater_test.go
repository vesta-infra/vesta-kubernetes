package services

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func jobScript(t *testing.T, req UpdateRequest) string {
	t.Helper()
	job := (&Updater{}).buildJob("j", req)
	return job.Spec.Template.Spec.Containers[0].Command[2]
}

func TestBuildJobPlainUpgradeSetsNothing(t *testing.T) {
	s := jobScript(t, UpdateRequest{Version: "0.12.4", Namespace: "vesta-system"})
	if strings.Contains(s, "--set") {
		t.Errorf("an upgrade must not set values:\n%s", s)
	}
	if !strings.Contains(s, "--reset-then-reuse-values \\\n  --wait") {
		t.Errorf("flags not contiguous:\n%s", s)
	}
}

func TestBuildJobAddsQuotedSets(t *testing.T) {
	s := jobScript(t, UpdateRequest{
		Version: "0.12.4", Namespace: "vesta-system",
		Set: []string{"certManager.cpanelWebhook.enabled=true", "x=it's"},
	})
	for _, want := range []string{
		"--version 0.12.4",
		"--reset-then-reuse-values \\\n  --set 'certManager.cpanelWebhook.enabled=true' \\\n",
		`--set 'x=it'"'"'s' \` + "\n  --wait",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("script missing %q:\n%s", want, s)
		}
	}
}

func TestSelfUpdateAvailableFollowsUpgraderAccount(t *testing.T) {
	t.Setenv("VESTA_RELEASE_NAME", "vesta")
	cs := fake.NewSimpleClientset()
	u := &Updater{Clientset: cs}
	if u.SelfUpdateAvailable(context.Background(), "vesta-system") {
		t.Fatal("available without the upgrader ServiceAccount")
	}
	_, _ = cs.CoreV1().ServiceAccounts("vesta-system").Create(context.Background(),
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "vesta-upgrader", Namespace: "vesta-system"}},
		metav1.CreateOptions{})
	if !u.SelfUpdateAvailable(context.Background(), "vesta-system") {
		t.Fatal("not available with the upgrader ServiceAccount")
	}
}

func TestCertManagerInstallIsPinned(t *testing.T) {
	s := certManagerScript("cert-manager")
	for _, want := range []string{
		"helm upgrade --install cert-manager oci://quay.io/jetstack/charts/cert-manager \\\n",
		"--version " + CertManagerVersion, "--namespace 'cert-manager'", "--set crds.enabled=true",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("script missing %q:\n%s", want, s)
		}
	}
	if job := helmJob("vesta-cert-manager-1", "vesta-system", s); job.Namespace != "vesta-system" ||
		job.Spec.Template.Spec.ServiceAccountName != "vesta-upgrader" {
		t.Errorf("job runs as %s in %s", job.Spec.Template.Spec.ServiceAccountName, job.Namespace)
	}
}
