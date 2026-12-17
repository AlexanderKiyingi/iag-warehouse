// Package hrdept reads HR's departments: the erp.department.* events and the
// GET /api/v1/departments list on iag-erp (HR). Warehouse keeps a copy of them
// in wh_departments (migration 044) and stores HR department codes wherever it
// records a department.
package hrdept

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	platformserviceauth "github.com/alvor-technologies/iag-platform-go/serviceauth"
)

// HR's department events. They travel on HR's operations topic in the same
// envelope as erp.employee.*; the key is the department code.
const (
	EventCreated     = "erp.department.created"
	EventUpdated     = "erp.department.updated"
	EventDeactivated = "erp.department.deactivated"
	EventReactivated = "erp.department.reactivated"
)

// IsEvent reports whether eventType is one of HR's department events.
func IsEvent(eventType string) bool {
	switch eventType {
	case EventCreated, EventUpdated, EventDeactivated, EventReactivated:
		return true
	}
	return false
}

// Department is one HR department as warehouse keeps it.
type Department struct {
	Code       string
	Name       string
	Active     bool
	ParentCode string
	// UpdatedAt is HR's own timestamp for the record; nil when HR sent none.
	UpdatedAt *time.Time
}

// NormalizeCode is how a department code is stored: trimmed and upper-cased,
// the same as HR's CreateDepartment does.
func NormalizeCode(code string) string { return strings.ToUpper(strings.TrimSpace(code)) }

// ErrNoCode is a department record with no code: it cannot be keyed.
var ErrNoCode = errors.New("department has no code")

// FromMap reads one department from a decoded JSON object: an event's data or
// an item of HR's list. Fields: code (required), name (defaults to the code),
// active (defaults to true), parent_code, updated_at (RFC 3339).
func FromMap(m map[string]any) (Department, error) {
	d := Department{
		Code:       NormalizeCode(str(m["code"])),
		Name:       strings.TrimSpace(str(m["name"])),
		Active:     true,
		ParentCode: NormalizeCode(str(m["parent_code"])),
	}
	if d.Code == "" {
		return d, ErrNoCode
	}
	if d.Name == "" {
		d.Name = d.Code
	}
	if v, ok := m["active"].(bool); ok {
		d.Active = v
	}
	if raw := strings.TrimSpace(str(m["updated_at"])); raw != "" {
		if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			t = t.UTC()
			d.UpdatedAt = &t
		}
	}
	return d, nil
}

// FromEvent reads the department an HR department event carries. A
// deactivated event always means inactive and a reactivated one active,
// whatever the data's own active field says.
func FromEvent(eventType string, data map[string]any) (Department, error) {
	d, err := FromMap(data)
	if err != nil {
		return d, err
	}
	switch eventType {
	case EventDeactivated:
		d.Active = false
	case EventReactivated:
		d.Active = true
	}
	return d, nil
}

// ParseList reads HR's department list response. HR answers {"items": [...]};
// {"data": [...]} and a bare array are accepted too. Items with no code are
// skipped; a code listed twice keeps its last entry.
func ParseList(body []byte) ([]Department, error) {
	var raw []map[string]any
	trimmed := strings.TrimSpace(string(body))
	if strings.HasPrefix(trimmed, "[") {
		if err := json.Unmarshal(body, &raw); err != nil {
			return nil, fmt.Errorf("decode department list: %w", err)
		}
	} else {
		var wrapped struct {
			Items []map[string]any `json:"items"`
			Data  []map[string]any `json:"data"`
		}
		if err := json.Unmarshal(body, &wrapped); err != nil {
			return nil, fmt.Errorf("decode department list: %w", err)
		}
		raw = wrapped.Items
		if raw == nil {
			raw = wrapped.Data
		}
		if raw == nil {
			return nil, errors.New("department list: no items in HR's response")
		}
	}
	out := make([]Department, 0, len(raw))
	seen := map[string]int{}
	for _, m := range raw {
		d, err := FromMap(m)
		if err != nil {
			continue
		}
		if i, ok := seen[d.Code]; ok {
			out[i] = d
			continue
		}
		seen[d.Code] = len(out)
		out = append(out, d)
	}
	return out, nil
}

func str(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case nil:
		return ""
	default:
		return fmt.Sprint(t)
	}
}

// Client reads HR's department list with a service token.
type Client struct {
	baseURL string
	http    *http.Client
	auth    *platformserviceauth.Client
}

// NewClient builds a client for HR at baseURL (UPSTREAM_ERP). The token is
// requested for audience iag.erp, as iag-production does; with no client
// secret the request goes out without one and HR will refuse it.
func NewClient(baseURL, tokenURL, clientID, clientSecret string) *Client {
	c := &Client{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		http:    &http.Client{Timeout: 15 * time.Second},
	}
	if tokenURL != "" && clientID != "" && clientSecret != "" {
		c.auth = platformserviceauth.NewClient(platformserviceauth.Options{
			TokenURL:     tokenURL,
			ClientID:     clientID,
			ClientSecret: clientSecret,
			Audience:     "iag.erp",
		})
	}
	return c
}

// Enabled is false when no HR URL is configured.
func (c *Client) Enabled() bool { return c != nil && c.baseURL != "" }

// ListPath asks for inactive departments as well. include_inactive is the
// contract; all=true is what HR's ListDepartments read before it.
const ListPath = "/api/v1/departments?include_inactive=true&all=true"

// ListDepartments reads every HR department, active or not.
func (c *Client) ListDepartments(ctx context.Context) ([]Department, error) {
	if !c.Enabled() {
		return nil, errors.New("HR department client disabled (UPSTREAM_ERP unset)")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+ListPath, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if c.auth != nil {
		if err := c.auth.AuthorizeRequest(ctx, req); err != nil {
			return nil, fmt.Errorf("service token: %w", err)
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		snippet := string(body)
		if len(snippet) > 200 {
			snippet = snippet[:200]
		}
		return nil, fmt.Errorf("HR departments: status %d: %s", resp.StatusCode, snippet)
	}
	return ParseList(body)
}

// Syncer stores a full department list. store.Store implements it.
type Syncer interface {
	SyncDepartments(ctx context.Context, list []Department) (SyncResult, error)
}

// SyncResult is what one catch-up changed.
type SyncResult struct {
	Upserted    int
	Deactivated int
}

// Run pulls HR's full list at boot and then every interval (0 = at boot only)
// until ctx is done. A failed pull is logged and retried at the next tick; the
// copy keeps whatever it last had.
func Run(ctx context.Context, client *Client, sink Syncer, every time.Duration) {
	if !client.Enabled() {
		log.Printf("warehouse: UPSTREAM_ERP unset — HR department catch-up off (departments come from erp.department.* events only)")
		return
	}
	once := func() {
		c, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		list, err := client.ListDepartments(c)
		if err != nil {
			log.Printf("warehouse: HR department catch-up failed: %v", err)
			return
		}
		res, err := sink.SyncDepartments(c, list)
		if err != nil {
			log.Printf("warehouse: HR department catch-up store failed: %v", err)
			return
		}
		log.Printf("warehouse: HR department catch-up: %d listed, %d marked inactive", res.Upserted, res.Deactivated)
	}
	once()
	if every <= 0 {
		return
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			once()
		}
	}
}
