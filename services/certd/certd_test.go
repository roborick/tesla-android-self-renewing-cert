package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const zone = "0123456789abcdef0123456789abcdef"

func setup(t *testing.T, domain string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	if domain != "" {
		write(t, filepath.Join(dir, "config.json"), `{"domain":"`+domain+`","cloudflare_zone_id":"`+zone+`"}`)
	}
	tpl := filepath.Join(t.TempDir(), "index.html")
	write(t, tpl, "go https://fullscreen.device.teslaandroid.com now")
	return dir, tpl
}

func write(t *testing.T, path, s string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

func issue(t *testing.T, path, domain string, from, to time.Time) {
	t.Helper()
	caKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "CA"}}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(from.Unix()), Subject: pkix.Name{CommonName: "leaf"},
		DNSNames: names(domain), NotBefore: from, NotAfter: to}
	der, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	b, err := encodePair(key, [][]byte{der})
	if err != nil {
		t.Fatal(err)
	}
	write(t, path, string(b))
}

func TestPrepareAlwaysLeavesLoadableFiles(t *testing.T) {
	for name, tc := range map[string]struct {
		domain, config, current, wantHost string
	}{
		"unconfigured":     {wantHost: fallbackDomain},
		"configured":       {domain: "car.example.org", wantHost: "car.example.org"},
		"corrupt config":   {config: "{", wantHost: fallbackDomain},
		"config injection": {config: `{"domain":"x\"\ninclude","cloudflare_zone_id":"` + zone + `"}`, wantHost: fallbackDomain},
		"truncated pem":    {domain: "car.example.org", current: "-----BEGIN PRIV", wantHost: "car.example.org"},
	} {
		t.Run(name, func(t *testing.T) {
			dir, tpl := setup(t, tc.domain)
			if tc.config != "" {
				write(t, filepath.Join(dir, "config.json"), tc.config)
			}
			if tc.current != "" {
				write(t, filepath.Join(dir, currentPEM), tc.current)
			}
			if err := prepare(dir, tpl); err != nil {
				t.Fatal(err)
			}
			if _, err := loadPair(filepath.Join(dir, currentPEM), tc.wantHost); err != nil {
				t.Fatal(err)
			}
			conf, _ := os.ReadFile(filepath.Join(dir, "site.conf"))
			if !strings.Contains(string(conf), strings.ReplaceAll(tc.wantHost, ".", `\.`)) {
				t.Fatalf("host missing from %s", conf)
			}
			hosts, _ := os.ReadFile(filepath.Join(dir, "hosts"))
			if !strings.Contains(string(hosts), frontendIP+" "+tc.wantHost+" fullscreen."+tc.wantHost+"\n") {
				t.Fatalf("hosts: %s", hosts)
			}
			page, _ := os.ReadFile(filepath.Join(dir, "www-redirect", "index.html"))
			if !strings.Contains(string(page), "https://fullscreen."+tc.wantHost+" ") {
				t.Fatalf("redirect page: %s", page)
			}
		})
	}
}

func TestPreparePromotesGoodNextAndDropsBadNext(t *testing.T) {
	now := time.Now()
	dir, tpl := setup(t, "car.example.org")
	cur, next := filepath.Join(dir, currentPEM), filepath.Join(dir, nextPEM)
	issue(t, cur, "car.example.org", now.Add(-80*24*time.Hour), now.Add(10*24*time.Hour))
	issue(t, next, "car.example.org", now, now.Add(90*24*time.Hour))
	if err := prepare(dir, tpl); err != nil {
		t.Fatal(err)
	}
	c, err := loadPair(cur, "car.example.org")
	if err != nil || needsRenewal(c, now) {
		t.Fatalf("next.pem was not promoted: %v", err)
	}
	write(t, next, "garbage")
	if err := prepare(dir, tpl); err != nil {
		t.Fatal(err)
	}
	if c2, err := loadPair(cur, "car.example.org"); err != nil || !c2.Equal(c) {
		t.Fatal("a bad next.pem replaced a good certificate")
	}
	if _, err := os.Stat(next); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("bad next.pem was kept")
	}
}

func TestStep(t *testing.T) {
	now := time.Date(2027, 6, 1, 0, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	for name, tc := range map[string]struct {
		now              time.Time
		left             time.Duration // on a 90-day certificate; 0 means placeholder
		obtains, restart int
		wantErr          bool
	}{
		"fresh certificate is left alone":   {now: now, left: 60 * day},
		"due renewal waits for next boot":   {now: now, left: 20 * day, obtains: 1},
		"nearly expired restarts at once":   {now: now, left: 2 * day, obtains: 1, restart: 1},
		"expired restarts at once":          {now: now, left: -9 * day, obtains: 1, restart: 1},
		"placeholder is replaced at once":   {now: now, obtains: 1, restart: 1},
		"unset clock never requests a cert": {now: time.Unix(0, 0), wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			dir, tpl := setup(t, "car.example.org")
			if tc.left != 0 {
				end := now.Add(tc.left)
				issue(t, filepath.Join(dir, currentPEM), "car.example.org", end.Add(-90*day), end)
			}
			if err := prepare(dir, tpl); err != nil {
				t.Fatal(err)
			}
			var obtains, restarts int
			d := &daemon{dir: dir, now: func() time.Time { return tc.now },
				obtain: func(context.Context, string, *Config) error {
					obtains++
					issue(t, filepath.Join(dir, nextPEM), "car.example.org", now, now.Add(90*day))
					return nil
				},
				restart: func() error { restarts++; return nil }}
			for range 2 { // the second pass must not ask for another certificate
				if err := d.step(context.Background()); (err != nil) != tc.wantErr {
					t.Fatalf("err = %v", err)
				}
			}
			if obtains != tc.obtains || restarts != tc.restart {
				t.Fatalf("obtains=%d restarts=%d", obtains, restarts)
			}
		})
	}
}

func TestOldAddressForwardsOnlyToARealCertificate(t *testing.T) {
	now := time.Now()
	dir, tpl := setup(t, "car.example.org")
	conf := func() string {
		t.Helper()
		if err := prepare(dir, tpl); err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(filepath.Join(dir, "site.conf"))
		return string(b)
	}
	if got := conf(); !strings.Contains(got, `ta_old_host = "^-$"`) {
		t.Fatalf("forwards to a self-signed placeholder: %s", got)
	}
	issue(t, filepath.Join(dir, currentPEM), "car.example.org", now, now.Add(90*24*time.Hour))
	if got := conf(); !strings.Contains(got, `ta_old_host = "^device\.teslaandroid\.com$"`) ||
		!strings.Contains(got, `ta_new_url = "https://car.example.org/"`) {
		t.Fatalf("does not forward: %s", got)
	}
}
