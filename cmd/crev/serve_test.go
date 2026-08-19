package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServeRejectsEmptySecret(t *testing.T) {
	t.Setenv("CREV_WEBHOOK_SECRET", "")
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "crev.yaml")
	body := []byte(`
gitlab:
  url: https://gitlab.example.com
llm:
  base_url: http://127.0.0.1:8000/v1
store:
  enabled: false
  path: ""
`)
	if err := os.WriteFile(cfgPath, body, 0o600); err != nil {
		t.Fatal(err)
	}
	root := newRoot()
	root.SetArgs([]string{"serve", "--config", cfgPath, "--addr", "127.0.0.1:0"})
	err := root.Execute()
	if err == nil {
		t.Fatal("expected empty-secret startup error")
	}
	if !strings.Contains(err.Error(), "CREV_WEBHOOK_SECRET") && !strings.Contains(err.Error(), "empty") {
		t.Fatalf("error %q", err)
	}
	ee, ok := err.(*exitError)
	if !ok || ee.code != 2 {
		t.Fatalf("exit: %v", err)
	}
}
