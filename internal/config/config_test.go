package config

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var (
	key1 = base64.StdEncoding.EncodeToString([]byte(strings.Repeat("a", 32)))
	key2 = base64.StdEncoding.EncodeToString([]byte(strings.Repeat("b", 32)))
)

func env(overrides map[string]string) func(string) string {
	base := map[string]string{
		"APP_ENV": "development", "DATABASE_URL": "postgres://u:db-secret@h/d", "NATS_URL": "nats://n:4222",
		"EVENTFORGE_MASTER_KEYS": "1:" + key1, "ALLOWED_ORIGINS": "http://localhost:4810",
	}
	for k, v := range overrides {
		base[k] = v
	}
	return func(k string) string { return base[k] }
}

func TestEveryRoleLoadsWithDefaults(t *testing.T) {
	for _, r := range []Role{RoleAPI, RolePublisher, RoleWorker, RoleScheduler, RoleCLI} {
		if _, err := Load(r, env(nil)); err != nil {
			t.Errorf("%s: %v", r, err)
		}
	}
}

func TestRejectsUnsafeConfiguration(t *testing.T) {
	prod := func(m map[string]string) map[string]string {
		m["APP_ENV"] = "production"
		if m["ALLOWED_ORIGINS"] == "" {
			m["ALLOWED_ORIGINS"] = "https://app.acme.com"
		}
		return m
	}
	for name, tc := range map[string]struct {
		role Role
		env  map[string]string
		want string
	}{
		"missing env":               {RoleAPI, map[string]string{"APP_ENV": ""}, "APP_ENV is required"},
		"unknown env":               {RoleAPI, map[string]string{"APP_ENV": "staging"}, "APP_ENV must be"},
		"missing database":          {RoleAPI, map[string]string{"DATABASE_URL": ""}, "DATABASE_URL is required"},
		"missing broker":            {RolePublisher, map[string]string{"NATS_URL": ""}, "NATS_URL is required"},
		"missing master key":        {RoleWorker, map[string]string{"EVENTFORGE_MASTER_KEYS": ""}, "EVENTFORGE_MASTER_KEYS is required"},
		"placeholder":               {RoleAPI, map[string]string{"EVENTFORGE_MASTER_KEYS": "CHANGE_ME"}, "placeholder"},
		"short master key":          {RoleAPI, map[string]string{"EVENTFORGE_MASTER_KEYS": "1:c2hvcnQ="}, "base64 of 32 bytes"},
		"duplicate key version":     {RoleAPI, map[string]string{"EVENTFORGE_MASTER_KEYS": "1:" + key1 + ",1:" + key2}, "duplicate"},
		"dev allowlist in prod":     {RoleWorker, prod(map[string]string{"DEV_WEBHOOK_ALLOWLIST": "receiver:8090"}), "must not be set"},
		"dev allowlist wildcard":    {RoleWorker, map[string]string{"DEV_WEBHOOK_ALLOWLIST": "*:8090"}, "wildcards"},
		"dev allowlist address":     {RoleWorker, map[string]string{"DEV_WEBHOOK_ALLOWLIST": "169.254.169.254:80"}, "IP addresses"},
		"dev allowlist no port":     {RoleWorker, map[string]string{"DEV_WEBHOOK_ALLOWLIST": "receiver"}, "name:port"},
		"insecure cookie in prod":   {RoleAPI, prod(map[string]string{"COOKIE_SECURE": "false"}), "COOKIE_SECURE"},
		"http origin in prod":       {RoleAPI, prod(map[string]string{"ALLOWED_ORIGINS": "http://app.acme.com"}), "must use https"},
		"no origin":                 {RoleAPI, map[string]string{"ALLOWED_ORIGINS": ""}, "ALLOWED_ORIGINS is required"},
		"wildcard origin":           {RoleAPI, map[string]string{"ALLOWED_ORIGINS": "*"}, "ALLOWED_ORIGINS must be"},
		"lease shorter than call":   {RoleWorker, map[string]string{"WORKER_HTTP_TIMEOUT": "55s"}, "WORKER_LEASE must exceed"},
		"ack wait shorter than run": {RoleWorker, map[string]string{"NATS_ACK_WAIT": "30s"}, "NATS_ACK_WAIT"},
		"bad duration":              {RoleScheduler, map[string]string{"RETRY_BASE_DELAY": "soon"}, "RETRY_BASE_DELAY"},
		"contradictory retry":       {RoleScheduler, map[string]string{"RETRY_MAX_DELAY": "1s"}, "RETRY_*"},
		"attempts out of range":     {RoleAPI, map[string]string{"DELIVERY_MAX_ATTEMPTS": "0"}, "DELIVERY_MAX_ATTEMPTS"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(tc.role, env(tc.env))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want an error containing %q", err, tc.want)
			}
			for _, secret := range []string{"db-secret", key1, key2, "c2hvcnQ="} {
				if strings.Contains(err.Error(), secret) {
					t.Fatal("the error echoes a secret")
				}
			}
		})
	}
}

func TestProductionDefaultsAreSafe(t *testing.T) {
	c, err := Load(RoleAPI, env(map[string]string{"APP_ENV": "production", "ALLOWED_ORIGINS": "https://app.acme.com"}))
	if err != nil {
		t.Fatal(err)
	}
	if !c.Production || !c.API.CookieSecure || len(c.Webhooks.Targets.DevAllowlist) != 0 {
		t.Fatalf("unsafe production defaults: %+v", c.API)
	}
}

func TestSecretsFromFilesAndKeyRotation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys")
	if err := os.WriteFile(path, []byte("1:"+key1+",2:"+key2+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(RoleWorker, env(map[string]string{"EVENTFORGE_MASTER_KEYS": "", "EVENTFORGE_MASTER_KEYS_FILE": path}))
	if err != nil || c.Webhooks.ActiveMasterKey != 2 || len(c.Webhooks.MasterKeys) != 2 {
		t.Fatalf("got version %d, %v", c.Webhooks.ActiveMasterKey, err)
	}
}
