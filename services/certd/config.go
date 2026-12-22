package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Config is read from <state dir>/config.json. The DNS token lives in its
// own file so the config can be shown or logged without exposing it.
type Config struct {
	Domain        string `json:"domain"`
	ZoneID        string `json:"cloudflare_zone_id,omitempty"` // only for names on Cloudflare
	Email         string `json:"email,omitempty"`
	ACMEDirectory string `json:"acme_directory,omitempty"`

	// Overrides used by the integration test.
	CloudflareAPI string `json:"cloudflare_api,omitempty"`
	DuckDNSAPI    string `json:"duckdns_api,omitempty"`
	DashperchAPI  string `json:"dashperch_api,omitempty"`
	Resolver      string `json:"resolver,omitempty"`
	ACMECAFile    string `json:"acme_ca_file,omitempty"`
}

const (
	letsEncrypt   = "https://acme-v02.api.letsencrypt.org/directory"
	cloudflareAPI = "https://api.cloudflare.com/client/v4"
	// fallbackDomain is used until a domain is configured. Its certificate is
	// self-signed, so the car shows a warning, but the web server still starts.
	fallbackDomain = "device.teslaandroid.com"
)

var (
	domainRE = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)
	zoneRE   = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

var errNotConfigured = errors.New("no config.json")

func loadConfig(dir string) (*Config, error) {
	b, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, errNotConfigured
	}
	if err != nil {
		return nil, err
	}
	c := &Config{}
	if err := json.Unmarshal(b, c); err != nil {
		return nil, fmt.Errorf("config.json: %w", err)
	}
	c.Domain = strings.ToLower(strings.TrimSpace(c.Domain))
	// The domain is written into the web server's config, so be strict.
	if len(c.Domain) > 230 || !domainRE.MatchString(c.Domain) {
		return nil, fmt.Errorf("config.json: %q is not a valid domain", c.Domain)
	}
	if label, ok := strings.CutSuffix(c.Domain, duckSuffix); ok {
		if strings.Contains(label, ".") {
			return nil, errors.New("config.json: use the plain <name>.duckdns.org address")
		}
	} else if label, ok := strings.CutSuffix(c.Domain, perchSuffix); ok {
		if strings.Contains(label, ".") {
			return nil, errors.New("config.json: use the plain <name>.dashperch.com address")
		}
	} else if !zoneRE.MatchString(c.ZoneID) {
		return nil, errors.New("config.json: cloudflare_zone_id must be 32 hex characters")
	}
	if c.ACMEDirectory == "" {
		c.ACMEDirectory = letsEncrypt
	}
	if c.CloudflareAPI == "" {
		c.CloudflareAPI = cloudflareAPI
	}
	if c.DuckDNSAPI == "" {
		c.DuckDNSAPI = duckAPI
	}
	if c.DashperchAPI == "" {
		c.DashperchAPI = perchAPI
	}
	return c, nil
}

func names(domain string) []string {
	return []string{domain, "fullscreen." + domain}
}

func loadToken(dir string) (string, error) {
	b, err := os.ReadFile(filepath.Join(dir, "dns.token"))
	if err != nil {
		return "", err
	}
	t := strings.TrimSpace(string(b))
	if t == "" {
		return "", errors.New("dns.token is empty")
	}
	return t, nil
}
