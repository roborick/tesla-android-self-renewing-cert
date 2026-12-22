package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	perchSuffix = ".dashperch.com"
	perchAPI    = "https://api.dashperch.com"
)

// dashperch uses the free name service in services/names, so the owner needs no account.
// The service only publishes challenge records. The certificate key stays on the device.
type dashperch struct {
	api, domain, token string
	http               *http.Client
}

func (p *dashperch) do(ctx context.Context, method, path string, body any, want int) ([]byte, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, p.api+path, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "tesla-android-certd")
	if p.token != "" {
		req.Header.Set("Authorization", "Bearer "+p.token)
	}
	resp, err := p.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("name service: %w", err)
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return nil, fmt.Errorf("name service: %w", err)
	}
	if resp.StatusCode != want {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(out, &e)
		return nil, fmt.Errorf("name service: HTTP %d: %q", resp.StatusCode, e.Error)
	}
	return out, nil
}

func (p *dashperch) present(ctx context.Context, name, value string) (func(context.Context) error, error) {
	rest, ok := strings.CutSuffix(name, p.domain)
	host := strings.TrimSuffix(strings.TrimPrefix(rest, "_acme-challenge."), ".")
	if !ok {
		return nil, fmt.Errorf("%s is not under %s", name, p.domain)
	}
	if _, err := p.do(ctx, http.MethodPut, "/v1/challenge", map[string]string{"host": host, "value": value}, http.StatusNoContent); err != nil {
		return nil, err
	}
	return func(ctx context.Context) error {
		_, err := p.do(ctx, http.MethodDelete, "/v1/challenge", map[string]string{"host": host}, http.StatusNoContent)
		return err
	}, nil
}

func (p *dashperch) settleTime() time.Duration { return 10 * time.Second }

// register asks for a free name and stores it, unless a domain is already configured.
// The token is written first: a config without its token would never work.
func register(ctx context.Context, dir, api string) (string, error) {
	c, err := loadConfig(dir)
	if err == nil {
		return c.Domain, nil
	}
	if !errors.Is(err, errNotConfigured) {
		return "", err
	}
	hc, err := httpClient(newResolver(""), "")
	if err != nil {
		return "", err
	}
	out, err := (&dashperch{api: api, http: hc}).do(ctx, http.MethodPost, "/v1/names", struct{}{}, http.StatusCreated)
	if err != nil {
		return "", err
	}
	var r struct {
		Domain string `json:"domain"`
		Token  string `json:"token"`
	}
	if err := json.Unmarshal(out, &r); err != nil {
		return "", fmt.Errorf("name service: %w", err)
	}
	label, ok := strings.CutSuffix(r.Domain, perchSuffix)
	if !ok || strings.Contains(label, ".") || !domainRE.MatchString(r.Domain) || r.Token == "" {
		return "", errors.New("name service: unexpected answer")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if err := writeAtomic(filepath.Join(dir, "dns.token"), []byte(r.Token), 0o600); err != nil {
		return "", err
	}
	nc := Config{Domain: r.Domain}
	if api != perchAPI {
		nc.DashperchAPI = api
	}
	b, err := json.Marshal(nc)
	if err != nil {
		return "", err
	}
	if err := writeAtomic(filepath.Join(dir, "config.json"), b, 0o600); err != nil {
		return "", err
	}
	log.Printf("this device is now %s", r.Domain)
	return r.Domain, nil
}
