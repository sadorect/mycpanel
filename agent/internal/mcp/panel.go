// Package mcp is mycpanel-mcp: a Model Context Protocol server that gives
// AI assistants the panel's REST API (/api/v1) as tools. It holds no power
// of its own: every call carries a panel API token, so the token's read or
// write ability, the account's own sites and the audit log all apply.
package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// Panel calls the panel's REST API.
type Panel struct {
	Base string // e.g. https://panel.example.com:8443
	HTTP *http.Client
	UA   string
}

// APIError is an answer of the panel other than 2xx.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string {
	switch e.Status {
	case 401:
		return "the panel refused the API token (wrong, expired or revoked): " + e.Message
	case 403:
		return "not allowed with this token: " + e.Message
	}
	return fmt.Sprintf("the panel answered %d: %s", e.Status, e.Message)
}

// Do sends one request and returns the JSON answer.
func (p *Panel) Do(ctx context.Context, token, method, path string, query url.Values, body any) (json.RawMessage, error) {
	u := strings.TrimRight(p.Base, "/") + "/api/v1" + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if p.UA != "" {
		req.Header.Set("User-Agent", p.UA)
	}
	c := p.HTTP
	if c == nil {
		c = http.DefaultClient
	}
	res, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cannot reach the panel: %w", err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("reading the panel's answer: %w", err)
	}
	if res.StatusCode/100 != 2 {
		return nil, &APIError{Status: res.StatusCode, Message: errorMessage(raw)}
	}
	if !json.Valid(raw) {
		return nil, fmt.Errorf("the panel did not answer JSON (is %s the panel's address?)", p.Base)
	}
	return raw, nil
}

// errorMessage is Laravel's "message", with validation errors spelled out.
func errorMessage(raw []byte) string {
	var e struct {
		Message string              `json:"message"`
		Errors  map[string][]string `json:"errors"`
	}
	if json.Unmarshal(raw, &e) != nil || (e.Message == "" && len(e.Errors) == 0) {
		s := strings.TrimSpace(string(raw))
		if len(s) > 300 {
			s = s[:300] + "…"
		}
		return s
	}
	if len(e.Errors) == 0 {
		return e.Message
	}
	keys := make([]string, 0, len(e.Errors))
	for k := range e.Errors {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		parts = append(parts, k+": "+strings.Join(e.Errors[k], " "))
	}
	return strings.Join(parts, "; ")
}
