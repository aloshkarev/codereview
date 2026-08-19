package config

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestLoadOmitsServerPointersUsesDefaults(t *testing.T) {
	path := writeConfig(t, minimalYAML)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Server.Workers != nil {
		t.Errorf("omitted workers = %v, want nil", *cfg.Server.Workers)
	}
	if cfg.Server.QueueSize != nil {
		t.Errorf("omitted queue_size = %v, want nil", *cfg.Server.QueueSize)
	}
	if cfg.Server.ShutdownGrace != nil {
		t.Errorf("omitted shutdown_grace = %v, want nil", *cfg.Server.ShutdownGrace)
	}
	if cfg.Server.JobTimeout != nil {
		t.Errorf("omitted job_timeout = %v, want nil", *cfg.Server.JobTimeout)
	}
	if cfg.Server.ListenAddr() != DefaultServerAddr {
		t.Errorf("ListenAddr() = %q, want %q", cfg.Server.ListenAddr(), DefaultServerAddr)
	}
	if cfg.Server.SecretEnv() != DefaultServerSecretEnv {
		t.Errorf("SecretEnv() = %q", cfg.Server.SecretEnv())
	}
	if cfg.Server.WorkerCount() != DefaultServerWorkers {
		t.Errorf("WorkerCount() = %d", cfg.Server.WorkerCount())
	}
	if cfg.Server.QueueCap() != DefaultServerQueueSize {
		t.Errorf("QueueCap() = %d", cfg.Server.QueueCap())
	}
	if cfg.Server.Grace() != DefaultServerShutdownGrace {
		t.Errorf("Grace() = %s", cfg.Server.Grace())
	}
	if cfg.Server.Timeout() != DefaultServerJobTimeout {
		t.Errorf("Timeout() = %s", cfg.Server.Timeout())
	}
	if len(cfg.Server.Projects) != 0 {
		t.Errorf("omitted projects = %v, want empty", cfg.Server.Projects)
	}
	budget := cfg.WorstCaseReviewBudget()
	if budget <= DefaultServerJobTimeout {
		t.Errorf("WorstCaseReviewBudget() = %s, want greater than default job timeout %s", budget, DefaultServerJobTimeout)
	}
}

func TestLoadServerPointersPreserveExplicitValues(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
server:
  addr: 127.0.0.1:9090
  secret_token_env: MY_HOOK_SECRET
  workers: 4
  queue_size: 16
  shutdown_grace: 45s
  job_timeout: 5m
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Server.ListenAddr() != "127.0.0.1:9090" {
		t.Errorf("addr = %q", cfg.Server.ListenAddr())
	}
	if cfg.Server.SecretEnv() != "MY_HOOK_SECRET" {
		t.Errorf("secret_token_env = %q", cfg.Server.SecretEnv())
	}
	if cfg.Server.Workers == nil || *cfg.Server.Workers != 4 {
		t.Errorf("workers = %v", cfg.Server.Workers)
	}
	if cfg.Server.QueueSize == nil || *cfg.Server.QueueSize != 16 {
		t.Errorf("queue_size = %v", cfg.Server.QueueSize)
	}
	if cfg.Server.ShutdownGrace == nil || time.Duration(*cfg.Server.ShutdownGrace) != 45*time.Second {
		t.Errorf("shutdown_grace = %v", cfg.Server.ShutdownGrace)
	}
	if cfg.Server.JobTimeout == nil || time.Duration(*cfg.Server.JobTimeout) != 5*time.Minute {
		t.Errorf("job_timeout = %v", cfg.Server.JobTimeout)
	}
}

func TestLoadServerExplicitZeroRejected(t *testing.T) {
	cases := []struct {
		name    string
		snippet string
		want    string
	}{
		{"workers", "server:\n  workers: 0\n", "workers"},
		{"queue_size", "server:\n  queue_size: 0\n", "queue_size"},
		{"shutdown_grace", "server:\n  shutdown_grace: 0s\n", "shutdown_grace"},
		{"job_timeout", "server:\n  job_timeout: 0s\n", "job_timeout"},
		{"addr", "server:\n  addr: not-an-address\n", "server.addr"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeConfig(t, minimalYAML+"\n"+tc.snippet)
			_, err := Load(path)
			if err == nil {
				t.Fatal("expected validation error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not contain %q", err, tc.want)
			}
		})
	}
}

func TestLoadServerProjects(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
server:
  projects:
    group/demo: /srv/crev/demo
    group/other: /srv/crev/other
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Server.Projects["group/demo"] != "/srv/crev/demo" || cfg.Server.Projects["group/other"] != "/srv/crev/other" {
		t.Errorf("projects = %v", cfg.Server.Projects)
	}
}

func TestLoadServerProjectsEmptyPathRejected(t *testing.T) {
	path := writeConfig(t, minimalYAML+`
server:
  projects:
    group/demo: ""
`)
	_, err := Load(path)
	if err == nil {
		t.Fatal("expected validation error")
	}
	if !strings.Contains(err.Error(), "server.projects") {
		t.Errorf("error %q does not name server.projects", err)
	}
}

func TestServerStructHasNoLiteralSecretField(t *testing.T) {
	typ := reflect.TypeOf(Server{})
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		yamlTag := f.Tag.Get("yaml")
		name, _, _ := strings.Cut(yamlTag, ",")
		if f.Name == "Secret" || f.Name == "Token" || name == "secret" || name == "token" {
			t.Fatalf("Server must not have a literal secret field, found %s yaml:%q", f.Name, yamlTag)
		}
	}
}
