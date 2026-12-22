package main

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/acme"
	_ "golang.org/x/crypto/x509roots/fallback" // Android keeps its roots where Go may not look.
)

// dnsProvider publishes a challenge record and returns a function that removes it.
type dnsProvider interface {
	present(ctx context.Context, name, value string) (func(context.Context) error, error)
	settleTime() time.Duration
}

// Android has no /etc/resolv.conf, so ask public resolvers directly.
func newResolver(override string) *net.Resolver {
	servers := []string{"1.1.1.1:53", "8.8.8.8:53"}
	if override != "" {
		servers = []string{override}
	}
	i := 0
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		s := servers[i%len(servers)]
		i++
		d := net.Dialer{Timeout: 5 * time.Second}
		return d.DialContext(ctx, network, s)
	}}
}

func httpClient(r *net.Resolver, caFile string) (*http.Client, error) {
	t := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 15 * time.Second, Resolver: r}).DialContext,
		TLSHandshakeTimeout: 15 * time.Second,
		ForceAttemptHTTP2:   true,
	}
	if caFile != "" {
		b, err := os.ReadFile(caFile)
		if err != nil {
			return nil, err
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(b) {
			return nil, errors.New("acme_ca_file has no certificates")
		}
		t.TLSClientConfig = &tls.Config{RootCAs: pool}
	}
	return &http.Client{Transport: t, Timeout: 60 * time.Second}, nil
}

func accountKey(dir string) (crypto.Signer, error) {
	path := filepath.Join(dir, "account.pem")
	if b, err := os.ReadFile(path); err == nil {
		if p, _ := pem.Decode(b); p != nil {
			if k, err := x509.ParseECPrivateKey(p.Bytes); err == nil {
				return k, nil
			}
		}
		log.Print("account.pem is unreadable; creating a new account")
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		return nil, err
	}
	return k, writeAtomic(path, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}), 0o600)
}

func waitTXT(ctx context.Context, r *net.Resolver, name, want string) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	for {
		if got, _ := r.LookupTXT(ctx, name); slices.Contains(got, want) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("DNS record %s did not appear: %w", name, ctx.Err())
		case <-time.After(3 * time.Second):
		}
	}
}

// obtain gets a certificate and stores it as next.pem.
func obtain(ctx context.Context, dir string, c *Config) error {
	resolver := newResolver(c.Resolver)
	plainHTTP, err := httpClient(resolver, "")
	if err != nil {
		return err
	}
	// RSA, because the stock web server config offers an RSA-only cipher.
	certKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return err
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{DNSNames: names(c.Domain)}, certKey)
	if err != nil {
		return err
	}
	var chain [][]byte
	if c.Domain == sharedDomain {
		chain, err = requestShared(ctx, plainHTTP, c.DashperchAPI, csr, 10*time.Second)
	} else {
		chain, err = requestACME(ctx, dir, c, resolver, plainHTTP, csr)
	}
	if err != nil {
		return err
	}
	b, err := encodePair(certKey, chain)
	if err != nil {
		return err
	}
	next := filepath.Join(dir, nextPEM)
	if err := writeAtomic(next, b, 0o600); err != nil {
		return err
	}
	_, err = loadPair(next, c.Domain)
	return err
}

// requestACME talks to the certificate authority itself, using DNS validation.
func requestACME(ctx context.Context, dir string, c *Config, resolver *net.Resolver, dnsHTTP *http.Client, csr []byte) ([][]byte, error) {
	token, err := loadToken(dir)
	if err != nil {
		return nil, err
	}
	acmeHTTP, err := httpClient(resolver, c.ACMECAFile)
	if err != nil {
		return nil, err
	}
	var dns dnsProvider = &cloudflare{api: c.CloudflareAPI, zone: c.ZoneID, token: token, http: dnsHTTP}
	if label, ok := strings.CutSuffix(c.Domain, duckSuffix); ok {
		dns = &duckdns{api: c.DuckDNSAPI, label: label, token: token, settle: 20 * time.Second, http: dnsHTTP}
	} else if strings.HasSuffix(c.Domain, perchSuffix) {
		dns = &dashperch{api: c.DashperchAPI, domain: c.Domain, token: token, http: dnsHTTP}
	}
	key, err := accountKey(dir)
	if err != nil {
		return nil, err
	}
	cl := &acme.Client{Key: key, HTTPClient: acmeHTTP, DirectoryURL: c.ACMEDirectory, UserAgent: "tesla-android-certd"}
	acct := &acme.Account{}
	if c.Email != "" {
		acct.Contact = []string{"mailto:" + c.Email}
	}
	if _, err := cl.Register(ctx, acct, acme.AcceptTOS); err != nil && !errors.Is(err, acme.ErrAccountAlreadyExists) {
		return nil, fmt.Errorf("account: %w", err)
	}
	order, err := cl.AuthorizeOrder(ctx, acme.DomainIDs(names(c.Domain)...))
	if err != nil {
		return nil, fmt.Errorf("order: %w", err)
	}
	orderURL := order.URI
	for _, u := range order.AuthzURLs {
		if err := authorize(ctx, cl, dns, resolver, u); err != nil {
			return nil, err
		}
	}
	if order, err = cl.WaitOrder(ctx, orderURL); err != nil {
		return nil, fmt.Errorf("order: %w", err)
	}
	chain, _, err := cl.CreateOrderCert(ctx, order.FinalizeURL, csr, true)
	if err != nil {
		// The library follows a Location header that servers may leave out of the
		// finalize response. The order URL is known, so collect the result there.
		done, werr := cl.WaitOrder(ctx, orderURL)
		if werr != nil || done.CertURL == "" {
			return nil, fmt.Errorf("finalize: %w", errors.Join(err, werr))
		}
		if chain, err = cl.FetchCert(ctx, done.CertURL, true); err != nil {
			return nil, fmt.Errorf("download: %w", err)
		}
	}
	return chain, nil
}

func authorize(ctx context.Context, cl *acme.Client, dns dnsProvider, r *net.Resolver, url string) error {
	z, err := cl.GetAuthorization(ctx, url)
	if err != nil {
		return err
	}
	if z.Status == acme.StatusValid {
		return nil
	}
	i := slices.IndexFunc(z.Challenges, func(c *acme.Challenge) bool { return c.Type == "dns-01" })
	if i < 0 {
		return fmt.Errorf("%s: no DNS challenge offered", z.Identifier.Value)
	}
	ch := z.Challenges[i]
	value, err := cl.DNS01ChallengeRecord(ch.Token)
	if err != nil {
		return err
	}
	name := "_acme-challenge." + z.Identifier.Value
	remove, err := dns.present(ctx, name, value)
	if err != nil {
		return err
	}
	defer func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if err := remove(cctx); err != nil {
			log.Printf("could not remove %s: %v", name, err)
		}
	}()
	if err := waitTXT(ctx, r, name+".", value); err != nil {
		return err
	}
	// One resolver seeing the record does not mean every name server has it.
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(dns.settleTime()):
	}
	if _, err := cl.Accept(ctx, ch); err != nil {
		return err
	}
	if _, err := cl.WaitAuthorization(ctx, z.URI); err != nil {
		return fmt.Errorf("%s: %w", z.Identifier.Value, err)
	}
	return nil
}
