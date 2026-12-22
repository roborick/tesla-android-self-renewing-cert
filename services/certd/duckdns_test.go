package main

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

func TestDuckDNSConfig(t *testing.T) {
	dir := t.TempDir()
	for domain, ok := range map[string]bool{"rick.duckdns.org": true, "a.b.duckdns.org": false, "car.example.org": false} {
		write(t, filepath.Join(dir, "config.json"), `{"domain":"`+domain+`"}`)
		if _, err := loadConfig(dir); (err == nil) != ok {
			t.Errorf("%s: %v", domain, err)
		}
	}
}

func TestDuckDNSErrorsDoNotLeakToken(t *testing.T) {
	d := &duckdns{api: "http://127.0.0.1:1", label: "x", token: "s3cret", http: http.DefaultClient}
	_, err := d.present(context.Background(), "", "v")
	if err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("err = %v", err)
	}
}
