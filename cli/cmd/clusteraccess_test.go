package cmd

import (
	"strings"
	"testing"
)

func TestClusterAccessChangesOnlyThatSetting(t *testing.T) {
	got := strings.Join(clusterAccessArgs("ns", "v", "0.12.0", true), " ")
	for _, want := range []string{"upgrade v ", "--namespace ns", "--version 0.12.0", "--reset-then-reuse-values", "--set clusterAccess.enabled=true"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
	// --install would create a second Vesta when the release name is wrong.
	if strings.Contains(got, "--install") || strings.Count(got, "--set ") != 1 {
		t.Errorf("does more than asked: %s", got)
	}
	if got := strings.Join(clusterAccessArgs("ns", "v", "1", false), " "); !strings.Contains(got, "clusterAccess.enabled=false") {
		t.Errorf("disable: %s", got)
	}
}

func TestInstalledChartVersion(t *testing.T) {
	list := []byte(`[{"name":"other","chart":"redis-1.0.0"},{"name":"vesta","chart":"vesta-0.12.0-rc.1"}]`)
	if v, err := chartVersion(list, "vesta"); err != nil || v != "0.12.0-rc.1" {
		t.Errorf("%q %v", v, err)
	}
	for _, name := range []string{"missing", "other"} {
		if _, err := chartVersion(list, name); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}
