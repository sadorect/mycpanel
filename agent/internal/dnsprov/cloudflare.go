package dnsprov

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// cloudflare speaks Cloudflare's v4 API with an API token.
type cloudflare struct {
	base, token string
	http        *http.Client
}

type cfResponse struct {
	Success bool `json:"success"`
	Errors  []struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"errors"`
	Result json.RawMessage `json:"result"`
}

func (c *cloudflare) do(ctx context.Context, method, path string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var r cfResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&r); err != nil {
		return fmt.Errorf("Cloudflare answered %s", resp.Status)
	}
	if !r.Success {
		var msgs []string
		for _, e := range r.Errors {
			msgs = append(msgs, fmt.Sprintf("%s (%d)", e.Message, e.Code))
		}
		if len(msgs) == 0 {
			msgs = append(msgs, resp.Status)
		}
		return fmt.Errorf("Cloudflare: %s", strings.Join(msgs, "; "))
	}
	if out != nil {
		return json.Unmarshal(r.Result, out)
	}
	return nil
}

func (c *cloudflare) check(ctx context.Context) error {
	var zones []struct{ ID string }
	return c.do(ctx, http.MethodGet, "/zones?per_page=1", nil, &zones)
}

// zone finds the zone holding name, trying it and each parent.
func (c *cloudflare) zone(ctx context.Context, name string) (string, string, error) {
	labels := strings.Split(name, ".")
	for i := 0; i < len(labels)-1; i++ {
		cand := strings.Join(labels[i:], ".")
		var zones []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		if err := c.do(ctx, http.MethodGet, "/zones?name="+url.QueryEscape(cand), nil, &zones); err != nil {
			return "", "", err
		}
		for _, z := range zones {
			if strings.EqualFold(z.Name, cand) {
				return z.ID, cand, nil
			}
		}
	}
	return "", "", nil
}

func (c *cloudflare) set(ctx context.Context, zoneID, _ string, name string, values []string) error {
	var existing []struct {
		ID      string `json:"id"`
		Content string `json:"content"`
	}
	zp := "/zones/" + url.PathEscape(zoneID) + "/dns_records"
	if err := c.do(ctx, http.MethodGet, zp+"?type=TXT&name="+url.QueryEscape(name), nil, &existing); err != nil {
		return err
	}
	want := map[string]bool{}
	for _, v := range values {
		want[v] = true
	}
	for _, e := range existing {
		if want[strings.Trim(e.Content, `"`)] {
			delete(want, strings.Trim(e.Content, `"`))
			continue
		}
		if err := c.do(ctx, http.MethodDelete, zp+"/"+url.PathEscape(e.ID), nil, nil); err != nil {
			return err
		}
	}
	for _, v := range values {
		if !want[v] {
			continue
		}
		rec := map[string]any{"type": "TXT", "name": name, "content": `"` + v + `"`, "ttl": 60, "comment": "ACME challenge (mycpanel)"}
		if err := c.do(ctx, http.MethodPost, zp, rec, nil); err != nil {
			return err
		}
	}
	return nil
}
