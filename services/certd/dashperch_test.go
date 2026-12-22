package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOlderFreeNamePublishesOnlyItsOwnRecords(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	ctx, domain := context.Background(), "abc234.dashperch.com"
	p := &dashperch{api: srv.URL, domain: domain, token: "secret", http: srv.Client()}
	for _, n := range names(domain) {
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

func TestRegisterKeepsAnOwnersDomain(t *testing.T) {
	for _, c := range []struct{ config, want string }{
		{"", sharedDomain},
		{`{"domain":"abc234.dashperch.com"}`, sharedDomain},
		{`{"domain":"me.duckdns.org"}`, "me.duckdns.org"},
	} {
		dir := t.TempDir()
		if c.config != "" {
			write(t, filepath.Join(dir, "config.json"), c.config)
		}
		if got, err := register(dir, perchAPI); err != nil || got != c.want {
			t.Fatal(c.config, got, err)
		}
		if cfg, err := loadConfig(dir); err != nil || cfg.Domain != c.want {
			t.Fatal(c.config, cfg, err)
		}
	}
	dir := t.TempDir()
	write(t, filepath.Join(dir, "config.json"), "{")
	if _, err := register(dir, perchAPI); err == nil {
		t.Fatal("replaced a damaged config instead of reporting it")
	}
}

func TestRequestShared(t *testing.T) {
	type answer struct {
		status int
		body   string
	}
	good := answer{200, `{"chain":"-----BEGIN CERTIFICATE-----\nAQID\n-----END CERTIFICATE-----\n"}`}
	wait := answer{202, `{"retry":10}`}
	drop := answer{0, ""}
	for name, c := range map[string]struct {
		answers []answer
		ok      bool
	}{
		"waits":               {[]answer{wait, wait, good}, true},
		"survives a drop":     {[]answer{wait, drop, good}, true},
		"stops when refused":  {[]answer{{429, `{"error":"full"}`}, good}, false},
		"needs a certificate": {[]answer{{200, `{"chain":""}`}, good}, false},
	} {
		t.Run(name, func(t *testing.T) {
			var bodies []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				a := c.answers[len(bodies)]
				bodies = append(bodies, string(b))
				if a.status == 0 {
					panic(http.ErrAbortHandler)
				}
				w.WriteHeader(a.status)
				_, _ = w.Write([]byte(a.body))
			}))
			defer srv.Close()
			chain, err := requestShared(context.Background(), srv.Client(), srv.URL, []byte("csr"), time.Millisecond)
			if (err == nil) != c.ok || c.ok && (len(chain) != 1 || len(bodies) != len(c.answers)) {
				t.Fatal(chain, err, len(bodies))
			}
			for _, b := range bodies {
				if b != `{"csr":"Y3Ny"}` {
					t.Fatal("the request changed between polls:", b)
				}
			}
		})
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
