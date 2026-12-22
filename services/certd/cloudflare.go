package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

type cloudflare struct {
	api, zone, token string
	http             *http.Client
}

func (c *cloudflare) do(ctx context.Context, method, path string, body, out any) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.api+"/zones/"+c.zone+path, r)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var env struct {
		Success bool `json:"success"`
		Errors  []struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"errors"`
		Result json.RawMessage `json:"result"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&env); err != nil {
		return fmt.Errorf("cloudflare %s: HTTP %d: %w", method, resp.StatusCode, err)
	}
	if resp.StatusCode >= 300 || !env.Success {
		return fmt.Errorf("cloudflare %s: HTTP %d: %v", method, resp.StatusCode, env.Errors)
	}
	if out != nil {
		return json.Unmarshal(env.Result, out)
	}
	return nil
}

func (c *cloudflare) addTXT(ctx context.Context, name, value string) (string, error) {
	var r struct {
		ID string `json:"id"`
	}
	err := c.do(ctx, http.MethodPost, "/dns_records", map[string]any{
		"type": "TXT", "name": name, "content": `"` + value + `"`, "ttl": 60,
		"comment": "Tesla Android certificate renewal",
	}, &r)
	return r.ID, err
}

func (c *cloudflare) deleteRecord(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/dns_records/"+id, nil, nil)
}

func (c *cloudflare) present(ctx context.Context, name, value string) (func(context.Context) error, error) {
	id, err := c.addTXT(ctx, name, value)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context) error { return c.deleteRecord(ctx, id) }, nil
}

func (c *cloudflare) settleTime() time.Duration { return 0 }
