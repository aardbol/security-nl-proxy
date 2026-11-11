package main

import (
	"strings"
	"testing"
	"time"
)

func TestLoadConfigDefaults(t *testing.T) {
	t.Setenv("ADDR", "")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.addr != ":8080" {
		t.Fatalf("addr = %q", cfg.addr)
	}
	if cfg.upstream != "https://www.security.nl" {
		t.Fatalf("upstream = %q", cfg.upstream)
	}
	if cfg.ttl != 60*time.Second {
		t.Fatalf("ttl = %v", cfg.ttl)
	}
}

func TestLoadConfigOverrides(t *testing.T) {
	t.Setenv("ADDR", ":9999")
	t.Setenv("UPSTREAM_BASE_URL", "https://example.com/base")
	t.Setenv("CACHE_TTL", "2m30s")
	t.Setenv("CACHE_MAX_KB", "123")
	t.Setenv("FETCH_CONCURRENCY", "4")
	t.Setenv("USER_AGENT", "probe-agent")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.addr != ":9999" || cfg.upstream != "https://example.com/base" ||
		cfg.ttl != 150*time.Second || cfg.cacheMaxKB != 123 ||
		cfg.fetchConcur != 4 || cfg.userAgent != "probe-agent" {
		t.Fatalf("cfg = %+v", cfg)
	}
}

func TestLoadConfigRejectsBadValues(t *testing.T) {
	cases := map[string]string{
		"UPSTREAM_BASE_URL": "not a url",
		"CACHE_TTL":         "-1",
		"FETCH_CONCURRENCY": "0",
	}
	for key, val := range cases {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, val)
			if _, err := loadConfig(); err == nil {
				t.Fatalf("want error for %s=%s", key, val)
			}
		})
	}
}

func TestEnvDurationAndInt(t *testing.T) {
	t.Setenv("X_D", "90s")
	if v, err := envDuration("X_D", time.Minute); err != nil || v != 90*time.Second {
		t.Fatalf("%v %v", v, err)
	}
	if v, err := envDuration("X_D_MISSING", time.Minute); err != nil || v != time.Minute {
		t.Fatalf("missing key: %v %v", v, err)
	}
	t.Setenv("X_I", "42")
	if v, err := envInt("X_I", 1); err != nil || v != 42 {
		t.Fatalf("%v %v", v, err)
	}
	t.Setenv("X_BAD", "elephant")
	if _, err := envInt("X_BAD", 1); err == nil || !strings.Contains(err.Error(), "X_BAD") {
		t.Fatalf("err = %v", err)
	}
}
