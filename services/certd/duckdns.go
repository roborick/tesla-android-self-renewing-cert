package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	duckSuffix = ".duckdns.org"
	duckAPI    = "https://www.duckdns.org"
)

// duckdns answers challenges on a free <name>.duckdns.org address. One TXT value
// covers the name and everything under it, so challenges run one at a time.
type duckdns struct {
	api, label, token string
	settle            time.Duration
	http              *http.Client
}

func (d *duckdns) update(ctx context.Context, q url.Values) error {
	q.Set("domains", d.label)
	q.Set("token", d.token)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.api+"/update?"+q.Encode(), nil)
	if err != nil {
		return errors.New("duckdns: bad API address")
	}
	resp, err := d.http.Do(req)
	if err != nil {
		// The error text would include the URL, and the URL holds the token.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("duckdns: %w", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1024))
	if err != nil {
		return fmt.Errorf("duckdns: %w", err)
	}
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(string(b), "OK") {
		return fmt.Errorf("duckdns: HTTP %d: update refused; check the name and token", resp.StatusCode)
	}
	return nil
}

func (d *duckdns) present(ctx context.Context, _, value string) (func(context.Context) error, error) {
	// Also point the name at the address the Pi intercepts.
	if err := d.update(ctx, url.Values{"ip": {frontendIP}}); err != nil {
		return nil, err
	}
	if err := d.update(ctx, url.Values{"txt": {value}}); err != nil {
		return nil, err
	}
	return func(ctx context.Context) error {
		return d.update(ctx, url.Values{"txt": {value}, "clear": {"true"}})
	}, nil
}

func (d *duckdns) settleTime() time.Duration { return d.settle }
