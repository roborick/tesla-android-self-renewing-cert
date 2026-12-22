package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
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
	// sharedDomain is the address every device answers to on its own Wi-Fi, each with
	// its own key and certificate.
	sharedDomain = "car.dashperch.com"
)

// dashperch renews the older free <random>.dashperch.com names.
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

// requestShared gets a certificate for the shared address. The name service talks to the
// certificate authority; it sees the signing request, never the key.
func requestShared(ctx context.Context, hc *http.Client, api string, csr []byte, pause time.Duration) ([][]byte, error) {
	body, err := json.Marshal(map[string]string{"csr": base64.RawURLEncoding.EncodeToString(csr)})
	if err != nil {
		return nil, err
	}
	failures := 0
	for {
		chain, retry, err := pollShared(ctx, hc, api, body)
		switch {
		case err == nil && chain != nil:
			return chain, nil
		case err == nil:
			failures = 0
		case !retry || failures >= 5:
			return nil, err
		default:
			failures++ // a dropped connection; the same request can be sent again
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("name service: %w", errors.Join(ctx.Err(), err))
		case <-time.After(pause):
		}
	}
}

func pollShared(ctx context.Context, hc *http.Client, api string, body []byte) (chain [][]byte, retry bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, api+"/v1/certificates", bytes.NewReader(body))
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "tesla-android-certd")
	resp, err := hc.Do(req)
	if err != nil {
		return nil, true, fmt.Errorf("name service: %w", err)
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return nil, true, fmt.Errorf("name service: %w", err)
	}
	var r struct {
		Chain string `json:"chain"`
		Error string `json:"error"`
	}
	jerr := json.Unmarshal(out, &r)
	switch resp.StatusCode {
	case http.StatusAccepted:
		return nil, false, nil
	case http.StatusOK:
	default:
		return nil, false, fmt.Errorf("name service: HTTP %d: %q", resp.StatusCode, r.Error)
	}
	if jerr != nil {
		return nil, false, fmt.Errorf("name service: %w", jerr)
	}
	for rest := []byte(r.Chain); ; {
		var p *pem.Block
		if p, rest = pem.Decode(rest); p == nil {
			break
		}
		if p.Type == "CERTIFICATE" {
			chain = append(chain, p.Bytes)
		}
	}
	if len(chain) == 0 {
		return nil, false, errors.New("name service: answer has no certificate")
	}
	return chain, false, nil
}

// register puts the device on the shared address, unless the owner chose a domain.
// A device with one of the older free names is moved too.
func register(dir, api string) (string, error) {
	c, err := loadConfig(dir)
	if err == nil && (c.Domain == sharedDomain || !strings.HasSuffix(c.Domain, perchSuffix)) {
		return c.Domain, nil
	}
	if err != nil && !errors.Is(err, errNotConfigured) {
		return "", err
	}
	nc := Config{Domain: sharedDomain}
	if api != perchAPI {
		nc.DashperchAPI = api
	}
	b, err := json.Marshal(nc)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if err := writeAtomic(filepath.Join(dir, "config.json"), b, 0o600); err != nil {
		return "", err
	}
	log.Printf("this device is now %s", sharedDomain)
	return sharedDomain, nil
}
