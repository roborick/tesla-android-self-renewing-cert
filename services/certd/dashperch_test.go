package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRegisterOnceAndPublishOwnRecords(t *testing.T) {
	created := 0
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/names" {
			created++
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"domain":"abc234.dashperch.com","token":"secret"}`))
			return
		}
		if r.Header.Get("Authorization") != "Bearer secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var b map[string]string
		_ = json.NewDecoder(r.Body).Decode(&b)
		calls = append(calls, r.Method+" "+b["host"]+" "+b["value"])
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	dir, ctx := t.TempDir(), context.Background()
	for range 2 {
		d, err := register(ctx, dir, srv.URL)
		if err != nil || d != "abc234.dashperch.com" {
			t.Fatal(d, err)
		}
	}
	if created != 1 {
		t.Fatalf("registered %d times", created)
	}
	if st, err := os.Stat(filepath.Join(dir, "dns.token")); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatal("token permissions", err)
	}
	c, err := loadConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	p := &dashperch{api: c.DashperchAPI, domain: c.Domain, token: "secret", http: srv.Client()}
	for _, n := range names(c.Domain) {
		remove, err := p.present(ctx, "_acme-challenge."+n, "v")
		if err != nil {
			t.Fatal(err)
		}
		if err := remove(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Join(calls, ","); got != "PUT  v,DELETE  ,PUT fullscreen v,DELETE fullscreen " {
		t.Fatal(got)
	}
	if _, err := p.present(ctx, "_acme-challenge.other.example", "v"); err == nil {
		t.Fatal("accepted a name that is not ours")
	}
}

func TestRegisterRefusesBadAnswersAndBadConfig(t *testing.T) {
	answer := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(answer))
	}))
	defer srv.Close()
	for _, answer = range []string{"", `{}`, `{"domain":"evil.example","token":"x"}`, `{"domain":"a.b.dashperch.com","token":"x"}`, `{"domain":"abc.dashperch.com"}`} {
		dir := t.TempDir()
		if _, err := register(context.Background(), dir, srv.URL); err == nil {
			t.Fatalf("accepted %q", answer)
		}
		if _, err := os.Stat(filepath.Join(dir, "config.json")); err == nil {
			t.Fatalf("wrote a config for %q", answer)
		}
	}
	dir := t.TempDir()
	write(t, filepath.Join(dir, "config.json"), "{")
	answer = `{"domain":"abc234.dashperch.com","token":"x"}`
	if _, err := register(context.Background(), dir, srv.URL); err == nil {
		t.Fatal("replaced a damaged config instead of reporting it")
	}
}

func TestRunSetsUpOnlyAnUnconfiguredDevice(t *testing.T) {
	n := 0
	d := &daemon{dir: t.TempDir(), now: func() time.Time { return clockFloor.Add(-time.Hour) },
		setup: func(context.Context) error { n++; return os.ErrPermission }}
	_ = d.step(context.Background())
	if n != 0 {
		t.Fatal("registered before the clock was set")
	}
	d.now = time.Now
	_ = d.step(context.Background())
	if n != 1 {
		t.Fatal("setup did not run")
	}
	write(t, filepath.Join(d.dir, "config.json"), `{"domain":"x.duckdns.org"}`)
	_ = d.step(context.Background())
	if n != 1 {
		t.Fatal("setup ran on a configured device")
	}
}
