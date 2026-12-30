// Package finassets asks Finance whether an asset tag is taken. Finance owns
// the asset list, and a machine has one tag everywhere.
package finassets

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Client reads Finance with this service's own sign-in.
type Client struct {
	base  string
	token func(context.Context) (string, error)
	http  *http.Client
}

// New returns nil without an address or a token source.
func New(base string, token func(context.Context) (string, error)) *Client {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" || token == nil {
		return nil
	}
	return &Client{base: base, token: token, http: &http.Client{Timeout: 10 * time.Second}}
}

// Taken says whether Finance already has an asset with this tag, in any state.
func (c *Client) Taken(ctx context.Context, tag string) (bool, error) {
	token, err := c.token(ctx)
	if err != nil {
		return false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/v1/fixed-assets/options?ref="+url.QueryEscape(tag), nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := c.http.Do(req)
	if err != nil {
		return false, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return false, err
	}
	if res.StatusCode != http.StatusOK {
		return false, fmt.Errorf("finance answered %d", res.StatusCode)
	}
	var out struct {
		Items *[]json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return false, err
	}
	if out.Items == nil {
		return false, fmt.Errorf("finance's answer has no items")
	}
	return len(*out.Items) > 0, nil
}
