package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPassphraseSources(t *testing.T) {
	path := filepath.Join(t.TempDir(), "p")
	if err := os.WriteFile(path, []byte(" from a file \r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(backupPassphraseEnv, "from the environment")
	if p, err := readPassphrase(path, true); err != nil || p != " from a file " {
		t.Errorf("file: %q, %v", p, err)
	}
	if p, err := readPassphrase("", true); err != nil || p != "from the environment" {
		t.Errorf("environment: %q, %v", p, err)
	}
}

func TestRestoreReport(t *testing.T) {
	r := restoreReport{StoppedApps: 2, Warnings: []string{"careful"}}
	if got := r.String(); !strings.Contains(got, "vesta backup start-apps") || !strings.Contains(got, "careful") {
		t.Error(got)
	}
	r.Preview = true
	if got := r.String(); !strings.Contains(got, "Nothing was changed") || strings.Contains(got, "start-apps") {
		t.Error(got)
	}
}
