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

// get reads one of Finance's answers into out. Anything but a 200 is an error.
func (c *Client) get(ctx context.Context, path string, out any) error {
	token, err := c.token(ctx)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("finance answered %d", res.StatusCode)
	}
	return json.Unmarshal(body, out)
}

// Taken says whether Finance already has an asset with this tag, in any state.
func (c *Client) Taken(ctx context.Context, tag string) (bool, error) {
	status, err := c.Status(ctx, tag)
	return status != "", err
}

// Status is the state of Finance's asset with this number, "" when it has none.
func (c *Client) Status(ctx context.Context, ref string) (string, error) {
	var out struct {
		Items *[]struct {
			Status string `json:"status"`
		} `json:"items"`
	}
	if err := c.get(ctx, "/v1/fixed-assets/options?ref="+url.QueryEscape(ref), &out); err != nil {
		return "", err
	}
	if out.Items == nil {
		return "", fmt.Errorf("finance's answer has no items")
	}
	if len(*out.Items) == 0 {
		return "", nil
	}
	if s := (*out.Items)[0].Status; s != "" {
		return s, nil
	}
	return "unknown", nil
}

// UnderConstructionOn says whether Finance has assets under construction
// turned on. Received assets are put in service from there.
func (c *Client) UnderConstructionOn(ctx context.Context) (bool, error) {
	var out struct {
		On *bool `json:"assetsUnderConstruction"`
	}
	if err := c.get(ctx, "/v1/fixed-assets/status", &out); err != nil {
		return false, err
	}
	if out.On == nil {
		return false, fmt.Errorf("finance's answer does not say")
	}
	return *out.On, nil
}
