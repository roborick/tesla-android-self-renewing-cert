package main

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// frontendIP is the address the netd patches redirect to the web server.
const frontendIP = "104.248.101.213"

const siteConf = `# Written by certd at every boot. Do not edit.
var.ta_pem = "%s"
var.ta_host = "%s"
var.ta_origin = "%s"
var.ta_redirect_root = "%s"
var.ta_old_host = "%s"
var.ta_new_url = "https://%s/"
`

// prepare runs to completion before the web server starts. Whatever is wrong
// with the config or the stored certificate, it leaves files the server can load.
func prepare(dir, redirectTemplate string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	domain := fallbackDomain
	c, err := loadConfig(dir)
	switch {
	case err == nil:
		domain = c.Domain
	case errors.Is(err, errNotConfigured):
		log.Print("no domain configured; using a self-signed certificate")
	default:
		log.Printf("ignoring bad config: %v", err)
	}

	if _, err := promote(dir, domain); err != nil {
		log.Print(err)
	}
	cur := filepath.Join(dir, currentPEM)
	leaf, err := loadPair(cur, domain)
	if err != nil {
		log.Printf("no usable certificate for %s (%v); writing a placeholder", domain, err)
		if err := writePlaceholder(cur, domain); err != nil {
			return err
		}
	}

	root := filepath.Join(dir, "www-redirect")
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	if t, err := os.ReadFile(redirectTemplate); err != nil {
		log.Printf("redirect page: %v", err)
	} else {
		page := regexp.MustCompile(`fullscreen\.device\.teslaandroid\.com`).
			ReplaceAllLiteral(t, []byte("fullscreen."+domain))
		if err := writeAtomic(filepath.Join(root, "index.html"), page, 0o644); err != nil {
			return err
		}
	}

	// The hotspot's DNS server reads this in place of /etc/hosts, so the names work
	// without internet. netd already forwards this address to the Pi.
	hosts := "127.0.0.1 localhost\n::1 ip6-localhost\n" + frontendIP + " " + strings.Join(names(domain), " ") + "\n"
	if err := writeAtomic(filepath.Join(dir, "hosts"), []byte(hosts), 0o644); err != nil {
		return err
	}

	// Send the address printed in the Tesla Android instructions to this device's own
	// name, but only once that name has a real certificate. "^-$" never matches a host.
	oldHost := "^-$"
	if leaf != nil && !selfSigned(leaf) && domain != fallbackDomain {
		oldHost = `^` + regexp.QuoteMeta(fallbackDomain) + `$`
	}

	quoted := regexp.QuoteMeta(domain)
	host := `(^|\.)` + quoted + `$`
	origin := `^https?://(fullscreen\.)?` + quoted + `(:[0-9]+)?$`
	return writeAtomic(filepath.Join(dir, "site.conf"),
		fmt.Appendf(nil, siteConf, cur, host, origin, root, oldHost, domain), 0o600)
}
