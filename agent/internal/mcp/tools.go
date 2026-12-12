package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
)

type param struct {
	Name     string
	Type     string // string, integer, boolean
	Desc     string
	In       string // path, query, body
	Required bool
	Enum     []string
	Min, Max int
}

// tool is one REST API call offered to the assistant.
type tool struct {
	Name, Title, Desc string
	Method, Path      string // Path has {name} for path params
	Params            []param
	Write             bool // needs a token that may change things
	Destructive       bool
}

var domainParam = param{Name: "domain", Type: "string", Desc: "The site's domain, e.g. example.com (see list_sites).", In: "path", Required: true}

var tools = []tool{
	{Name: "whoami", Title: "Account and token", Desc: "The account the API token belongs to, the token's abilities (read, write) and the hosting plan's usage.",
		Method: "GET", Path: "/me"},
	{Name: "list_sites", Title: "List sites", Desc: "The account's sites: domain, status, PHP version, web folder, aliases.",
		Method: "GET", Path: "/sites"},
	{Name: "get_site_status", Title: "Site status", Desc: "One site at a glance: its settings, open alerts, newest Git deploy, newest backup and newest restore test.",
		Method: "GET", Path: "/sites/{domain}/status", Params: []param{domainParam}},
	{Name: "get_recent_errors", Title: "Recent errors", Desc: "The newest lines of the site's web server error log and PHP error log. Start here when a site shows errors.",
		Method: "GET", Path: "/sites/{domain}/errors", Params: []param{domainParam,
			{Name: "lines", Type: "integer", Desc: "Lines per log (default 50).", In: "query", Min: 1, Max: 500}}},
	{Name: "get_site_logs", Title: "Site log", Desc: "The end of one of the site's logs, optionally only lines containing a text.",
		Method: "GET", Path: "/sites/{domain}/logs", Params: []param{domainParam,
			{Name: "file", Type: "string", Desc: "Which log.", In: "query", Required: true, Enum: []string{"access", "error", "php-error", "php-slow"}},
			{Name: "lines", Type: "integer", Desc: "How many lines (default 200).", In: "query", Min: 1, Max: 2000},
			{Name: "grep", Type: "string", Desc: "Only lines containing this text.", In: "query"}}},
	{Name: "get_site_stats", Title: "Visitor statistics", Desc: "Visits, pages, status codes, referrers and bandwidth from the site's access logs.",
		Method: "GET", Path: "/sites/{domain}/stats", Params: []param{domainParam,
			{Name: "days", Type: "integer", Desc: "How many days back, today included (default 30).", In: "query", Min: 1, Max: 90}}},
	{Name: "list_alerts", Title: "Open alerts", Desc: "Problems the panel currently sees with the account's sites (failed backups or restore tests, certificates, ...).",
		Method: "GET", Path: "/alerts"},
	{Name: "list_mailboxes", Title: "List mailboxes", Desc: "The site's mailboxes with quota and usage.",
		Method: "GET", Path: "/sites/{domain}/mailboxes", Params: []param{domainParam}},
	{Name: "list_databases", Title: "List databases", Desc: "The account's MySQL and PostgreSQL databases.",
		Method: "GET", Path: "/databases"},
	{Name: "list_deployments", Title: "List deployments", Desc: "The site's 20 newest Git deployments with status, commit and error.",
		Method: "GET", Path: "/sites/{domain}/deployments", Params: []param{domainParam}},
	{Name: "list_backups", Title: "List backups", Desc: "The site's backups at a destination, its recent backup runs and its newest restore test with each check.",
		Method: "GET", Path: "/sites/{domain}/backups", Params: []param{domainParam,
			{Name: "destination", Type: "string", Desc: "Where the backups are kept (default local).", In: "query", Enum: []string{"local", "s3"}}}},

	{Name: "back_up_site", Title: "Back up a site", Desc: "Queues a backup of the site now (files, and its databases unless databases is false). Check list_backups for the result.",
		Method: "POST", Path: "/sites/{domain}/backups", Write: true, Params: []param{domainParam,
			{Name: "destination", Type: "string", Desc: "Where to keep it (default local).", In: "body", Enum: []string{"local", "s3"}},
			{Name: "keep", Type: "integer", Desc: "How many backups to keep at that destination (older ones are deleted).", In: "body", Min: 1, Max: 365},
			{Name: "databases", Type: "boolean", Desc: "Include the account's databases (default true).", In: "body"}}},
	{Name: "deploy_site", Title: "Deploy a site", Desc: "Queues a Git deploy of the newest commit of the site's branch. Check list_deployments for the result.",
		Method: "POST", Path: "/sites/{domain}/deploy", Write: true, Params: []param{domainParam}},
	{Name: "create_mailbox", Title: "Create a mailbox", Desc: "Creates a mailbox local@domain. The answer holds its password, shown only this once: pass it on to the user.",
		Method: "POST", Path: "/sites/{domain}/mailboxes", Write: true, Params: []param{domainParam,
			{Name: "local", Type: "string", Desc: "The part before the @.", In: "body", Required: true},
			{Name: "quota_mb", Type: "integer", Desc: "Quota in MB.", In: "body", Min: 1, Max: 1048576}}},
	{Name: "delete_mailbox", Title: "Delete a mailbox", Desc: "Deletes the mailbox local@domain and all its mail. This cannot be undone: ask the user first.",
		Method: "DELETE", Path: "/sites/{domain}/mailboxes/{local}", Write: true, Destructive: true, Params: []param{domainParam,
			{Name: "local", Type: "string", Desc: "The part before the @.", In: "path", Required: true}}},
}

func toolByName(name string) *tool {
	for i := range tools {
		if tools[i].Name == name {
			return &tools[i]
		}
	}
	return nil
}

// describe is the tool as tools/list gives it.
func (t *tool) describe() map[string]any {
	props := map[string]any{}
	req := []string{}
	for _, p := range t.Params {
		s := map[string]any{"type": p.Type, "description": p.Desc}
		if len(p.Enum) > 0 {
			s["enum"] = p.Enum
		}
		if p.Type == "integer" && p.Max > 0 {
			s["minimum"], s["maximum"] = p.Min, p.Max
		}
		props[p.Name] = s
		if p.Required {
			req = append(req, p.Name)
		}
	}
	schema := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(req) > 0 {
		schema["required"] = req
	}
	return map[string]any{
		"name": t.Name, "title": t.Title, "description": t.Desc, "inputSchema": schema,
		"annotations": map[string]any{"title": t.Title, "readOnlyHint": !t.Write, "destructiveHint": t.Destructive,
			"idempotentHint": !t.Write, "openWorldHint": false},
	}
}

// call checks the arguments and makes the request.
func (t *tool) call(ctx context.Context, p *Panel, token string, args map[string]any) (json.RawMessage, error) {
	path := t.Path
	q := url.Values{}
	body := map[string]any{}
	known := map[string]bool{}
	for _, pr := range t.Params {
		known[pr.Name] = true
		v, ok := args[pr.Name]
		if !ok || v == nil {
			if pr.Required {
				return nil, fmt.Errorf("%s is required", pr.Name)
			}
			continue
		}
		val, s, err := pr.check(v)
		if err != nil {
			return nil, err
		}
		switch pr.In {
		case "path":
			if s == "" || strings.ContainsAny(s, "/\\") || s == "." || s == ".." {
				return nil, fmt.Errorf("%s is not valid", pr.Name)
			}
			path = strings.Replace(path, "{"+pr.Name+"}", url.PathEscape(s), 1)
		case "query":
			q.Set(pr.Name, s)
		default:
			body[pr.Name] = val
		}
	}
	for k := range args {
		if !known[k] {
			return nil, fmt.Errorf("unknown argument %q", k)
		}
	}
	var b any
	if t.Method == "POST" {
		b = body
	}
	return p.Do(ctx, token, t.Method, path, q, b)
}

// check returns the value for a JSON body and its text for a URL.
func (pr param) check(v any) (any, string, error) {
	switch pr.Type {
	case "integer":
		var n float64
		switch x := v.(type) {
		case float64:
			n = x
		case string: // some clients send numbers as text
			f, err := strconv.ParseFloat(x, 64)
			if err != nil {
				return nil, "", fmt.Errorf("%s must be a whole number", pr.Name)
			}
			n = f
		default:
			return nil, "", fmt.Errorf("%s must be a whole number", pr.Name)
		}
		if n != math.Trunc(n) || (pr.Max > 0 && (n < float64(pr.Min) || n > float64(pr.Max))) {
			return nil, "", fmt.Errorf("%s must be a whole number from %d to %d", pr.Name, pr.Min, pr.Max)
		}
		return int64(n), strconv.FormatInt(int64(n), 10), nil
	case "boolean":
		switch x := v.(type) {
		case bool:
			return x, strconv.FormatBool(x), nil
		case string:
			if x == "true" || x == "false" {
				return x == "true", x, nil
			}
		}
		return nil, "", fmt.Errorf("%s must be true or false", pr.Name)
	default:
		s, ok := v.(string)
		if !ok {
			return nil, "", fmt.Errorf("%s must be text", pr.Name)
		}
		s = strings.TrimSpace(s)
		if len(pr.Enum) > 0 {
			for _, e := range pr.Enum {
				if s == e {
					return s, s, nil
				}
			}
			return nil, "", fmt.Errorf("%s must be one of %s", pr.Name, strings.Join(pr.Enum, ", "))
		}
		if len(s) > 500 {
			return nil, "", fmt.Errorf("%s is too long", pr.Name)
		}
		return s, s, nil
	}
}
