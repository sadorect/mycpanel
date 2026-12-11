package domains

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

func TestRulesValidation(t *testing.T) {
	bad := []Rules{
		{Canonical: "both"},
		{Redirects: []Redirect{{From: "old", To: "/new"}}},
		{Redirects: []Redirect{{From: "/old page", To: "/new"}}},
		{Redirects: []Redirect{{From: "/a/../b", To: "/new"}}},
		{Redirects: []Redirect{{From: "/.well-known/acme-challenge/x", To: "/new"}}},
		{Redirects: []Redirect{{From: "/old", To: "/new; return 200 hacked"}}},
		{Redirects: []Redirect{{From: "/old", To: "/new\n}"}}},
		{Redirects: []Redirect{{From: "/old", To: "https://example.com/$host"}}},
		{Redirects: []Redirect{{From: "/old", To: `https://example.com/"x`}}},
		{Redirects: []Redirect{{From: "/old", To: "javascript:alert(1)"}}},
		{Redirects: []Redirect{{From: "/old", To: "//evil.example"}}},
		{Redirects: []Redirect{{From: "/old", To: "/new", Code: 303}}},
		{Redirects: []Redirect{{From: "/old", To: "/old"}}},
		{Redirects: []Redirect{{From: "/", To: "/x", Prefix: true}}},
		{Redirects: []Redirect{{From: "/a", To: "/b"}, {From: "/a/", To: "/c"}}},
		{Redirects: []Redirect{{From: "/a", To: "/b?x=1", Prefix: true}}},
		{Protected: []Protected{{Path: "/admin"}}},
		{Protected: []Protected{{Path: "/admin", Users: []ProtectedUser{{Name: "a b", Password: "longenough"}}}}},
		{Protected: []Protected{{Path: "/admin", Users: []ProtectedUser{{Name: "ann:x", Password: "longenough"}}}}},
		{Protected: []Protected{{Path: "/admin", Users: []ProtectedUser{{Name: "ann", Password: "short"}}}}},
		{Protected: []Protected{{Path: "/admin", Realm: `x"; deny all; #`, Users: []ProtectedUser{{Name: "ann", Password: "longenough"}}}}},
		{Protected: []Protected{{Path: "/.well-known", Users: []ProtectedUser{{Name: "ann", Password: "longenough"}}}}},
		{ErrorPages: map[string]string{"200": "/x.html"}},
		{ErrorPages: map[string]string{"404": "404.html"}},
		{ErrorPages: map[string]string{"404": "/404.html; root /etc"}},
	}
	for i, r := range bad {
		if _, err := normalizeRules(r); KindOf(err) != KindInvalid {
			t.Errorf("case %d accepted: %+v (%v)", i, r, err)
		}
	}
	good, err := normalizeRules(Rules{
		Canonical:  "bare",
		Redirects:  []Redirect{{From: "/a", To: "/b"}, {From: "/blog/old/", To: "https://new.example.com/blog?ref=old", Code: 302}, {From: "/shop", To: "https://shop.example.com/", Prefix: true}},
		Protected:  []Protected{{Path: "/admin/secret/", Users: []ProtectedUser{{Name: "bob", Password: "longenough"}, {Name: "ann", Password: "longenough"}}}, {Path: "/admin", Realm: "Staff only", Users: []ProtectedUser{{Name: "ann", Password: "longenough"}}}},
		ErrorPages: map[string]string{"404": "/errors/404.html", "503": ""},
	})
	if err != nil {
		t.Fatal(err)
	}
	if good.Redirects[0].From != "/blog/old" || good.Redirects[0].Code != 302 || good.Redirects[2].Code != 301 {
		t.Errorf("redirects not normalized: %+v", good.Redirects)
	}
	if good.Protected[0].Path != "/admin" || good.Protected[1].Path != "/admin/secret" || good.Protected[1].Users[0].Name != "ann" || good.Protected[1].Realm != "Restricted area" {
		t.Errorf("protected not normalized: %+v", good.Protected)
	}
	if len(good.ErrorPages) != 1 {
		t.Errorf("empty error page kept: %v", good.ErrorPages)
	}
}

func TestSetRules(t *testing.T) {
	for _, kind := range []string{"nginx", "apache"} {
		t.Run(kind, func(t *testing.T) {
			m, host, root := newManager(t, kind)
			m.AuthDir = filepath.Join(root, "auth")
			if _, err := m.Create(CreateSpec{Domain: "example.com", User: "examp", PHP: "8.3"}); err != nil {
				t.Fatal(err)
			}
			conf, _ := m.confPaths("example.com")
			rules := Rules{
				Canonical:  "www",
				Redirects:  []Redirect{{From: "/old", To: "/new"}, {From: "/shop", To: "https://shop.example.net", Prefix: true, Code: 302}},
				Protected:  []Protected{{Path: "/admin", Users: []ProtectedUser{{Name: "ann", Password: "correct horse"}}}},
				ErrorPages: map[string]string{"404": "/404.html"},
			}
			res, err := m.SetRules(RulesSpec{Domain: "example.com", Rules: rules})
			if err != nil || res.Status != "updated" {
				t.Fatalf("%+v %v", res, err)
			}
			b, _ := os.ReadFile(conf)
			config := string(b)
			file := m.authFile("example.com", "/admin")
			want := map[string][]string{
				"nginx": {"return 301 $scheme://www.$host$request_uri;", "error_page 404 /404.html;", `if ($uri ~ "^/admin(?:/|$)")`, "set $mycpanel_auth_file " + file + ";",
					"location = /old {\n        return 301 /new$is_args$args;", `rewrite "^/shop/(.*)$" https://shop.example.net/$1 redirect;`},
				"apache": {"RewriteRule ^ %{REQUEST_SCHEME}://www.%{HTTP_HOST}%{REQUEST_URI} [R=301,L]", "ErrorDocument 404 /404.html", `<LocationMatch "^/admin(?:/|$)">`,
					`AuthUserFile "` + file + `"`, `RedirectMatch 301 "^/old$" "/new"`, `RedirectMatch 302 "^/shop/(.*)$" "https://shop.example.net/$1"`},
			}[kind]
			for _, w := range want {
				if !strings.Contains(config, w) {
					t.Errorf("config lacks %q:\n%s", w, config)
				}
			}
			// the password is hashed into the file, never kept in the record
			pw := readAuthFile(file)["ann"]
			if !strings.HasPrefix(pw, "$2y$") || bcrypt.CompareHashAndPassword([]byte("$2a$"+strings.TrimPrefix(pw, "$2y$")), []byte("correct horse")) != nil {
				t.Fatalf("hash: %q", pw)
			}
			if st, _ := os.Stat(file); st.Mode().Perm() != 0o640 {
				t.Errorf("password file mode %v", st.Mode())
			}
			recb, _ := os.ReadFile(m.recordPath("example.com"))
			if strings.Contains(string(recb), "correct horse") || strings.Contains(string(recb), "$2y$") {
				t.Fatal("the record keeps a password")
			}
			// same rules without passwords: unchanged, the hash kept
			rules.Protected[0].Users[0].Password = ""
			if res, err := m.SetRules(RulesSpec{Domain: "example.com", Rules: rules}); err != nil || res.Status != "unchanged" {
				t.Fatalf("unchanged: %+v %v", res, err)
			}
			// a new user needs a password; an existing one keeps hers
			rules.Protected[0].Users = append(rules.Protected[0].Users, ProtectedUser{Name: "bob"})
			if _, err := m.SetRules(RulesSpec{Domain: "example.com", Rules: rules}); err == nil || !strings.Contains(err.Error(), "bob needs a password") {
				t.Fatalf("user without password: %v", err)
			}
			rules.Protected[0].Users[1].Password = "another secret"
			if _, err := m.SetRules(RulesSpec{Domain: "example.com", Rules: rules}); err != nil {
				t.Fatal(err)
			}
			users := readAuthFile(file)
			if users["ann"] != pw || users["bob"] == "" {
				t.Fatalf("users after adding bob: %v", users)
			}
			// a web server that refuses the config: everything rolled back
			host.testFails = true
			if _, err := m.SetRules(RulesSpec{Domain: "example.com", Rules: Rules{Protected: []Protected{{Path: "/private", Users: []ProtectedUser{{Name: "eve", Password: "longenough"}}}}}}); err == nil {
				t.Fatal("accepted a config the server refused")
			}
			host.testFails = false
			if exists(m.authFile("example.com", "/private")) || readAuthFile(file)["bob"] == "" {
				t.Fatal("password files not rolled back")
			}
			b2, _ := os.ReadFile(conf)
			if string(b2) != string(b) && !strings.Contains(string(b2), "/admin") {
				t.Fatal("config not rolled back")
			}
			// a redirect of an app's path is refused
			rec, _ := m.load("example.com")
			rec.Proxies = []Proxy{{Path: "/old", Port: 20001, App: "api"}}
			_ = m.saveRecord(*rec)
			if _, err := m.SetRules(RulesSpec{Domain: "example.com", Rules: Rules{Redirects: []Redirect{{From: "/old", To: "/x"}}}}); err == nil || !strings.Contains(err.Error(), "served by the app api") {
				t.Fatalf("conflict: %v", err)
			}
			rec.Proxies = nil
			_ = m.saveRecord(*rec)
			// clearing removes the files and the directives
			if _, err := m.SetRules(RulesSpec{Domain: "example.com"}); err != nil {
				t.Fatal(err)
			}
			b, _ = os.ReadFile(conf)
			if strings.Contains(string(b), "auth") || strings.Contains(string(b), "/old") || exists(file) {
				t.Fatalf("rules left behind:\n%s", b)
			}
			rec, _ = m.load("example.com")
			if rec.Rules != nil {
				t.Fatalf("record keeps rules: %+v", rec.Rules)
			}
			// deleting the site removes its password files
			if _, err := m.SetRules(RulesSpec{Domain: "example.com", Rules: Rules{Protected: []Protected{{Path: "/", Users: []ProtectedUser{{Name: "ann", Password: "longenough"}}}}}}); err != nil {
				t.Fatal(err)
			}
			if _, err := m.Delete(DeleteSpec{Domain: "example.com"}); err != nil {
				t.Fatal(err)
			}
			if exists(filepath.Join(m.AuthDir, "example.com")) {
				t.Fatal("password files outlived the site")
			}
		})
	}
}

func TestSetRulesPreconditions(t *testing.T) {
	m, host, _ := newManager(t, "apache")
	if _, err := m.Create(CreateSpec{Domain: "example.com", User: "examp"}); err != nil {
		t.Fatal(err)
	}
	host.noRewrite = true
	if _, err := m.SetRules(RulesSpec{Domain: "example.com", Rules: Rules{Canonical: "bare"}}); err == nil || !strings.Contains(err.Error(), "a2enmod rewrite") {
		t.Fatalf("no mod_rewrite: %v", err)
	}
	// without AuthDir: no protected folders
	if _, err := m.SetRules(RulesSpec{Domain: "example.com", Rules: Rules{Protected: []Protected{{Path: "/a", Users: []ProtectedUser{{Name: "ann", Password: "longenough"}}}}}}); err == nil {
		t.Fatal("protected folder without AuthDir")
	}
	// the preferred name must be on the certificate
	rec, _ := m.load("example.com")
	rec.HTTPS = &HTTPS{Names: []string{"example.com"}}
	_ = m.saveRecord(*rec)
	host.noRewrite = false
	if _, err := m.SetRules(RulesSpec{Domain: "example.com", Rules: Rules{Canonical: "www"}}); err == nil || !strings.Contains(err.Error(), "does not cover www.example.com") {
		t.Fatalf("uncovered www: %v", err)
	}
	if _, err := m.SetRules(RulesSpec{Domain: "nope.example", Rules: Rules{}}); KindOf(err) != KindNotFound {
		t.Fatalf("unknown site: %v", err)
	}
}
