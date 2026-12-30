package domains

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCreateWritesTheChosenPage(t *testing.T) {
	for _, blank := range []bool{false, true} {
		m, _, _ := newManager(t, "nginx")
		if _, err := m.Create(CreateSpec{Domain: "shop.com", User: "shop", BlankPage: blank}); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(m.docRoot("shop.com", "shop", ""), "index.html"))
		if err != nil || !IsPlaceholder("index.html", b) || strings.Contains(string(b), "Hosted by mycpanel") == blank {
			t.Errorf("blank=%v: %v\n%s", blank, err, b)
		}
	}
}

func TestPlaceholder(t *testing.T) {
	long := strings.Repeat(strings.Repeat("a", 60)+".", 4) + "com"
	for _, c := range []struct{ domain, php, file string }{{"shop.com", "", "index.html"}, {"shop.com", "8.4", "index.php"}, {long, "8.4", "index.php"}} {
		name, body := placeholder(c.domain, c.php, false)
		if name != c.file || !strings.Contains(body, "<h1>"+c.domain+"</h1>") || strings.Contains(body, "{{") {
			t.Errorf("%s: wrong page %s:\n%s", c.domain, name, body)
		}
		if strings.Contains(body, "<?") != (c.php != "") {
			t.Errorf("%s: PHP code belongs in index.php only", name)
		}
		if strings.Contains(body, "src=") || strings.Contains(body, "href=") || strings.Contains(body, "url(") {
			t.Error("the page must not load anything")
		}
		if !IsPlaceholder(name, []byte(body)) {
			t.Errorf("%s: own page not recognised", name)
		}
		// a page the owner changed or added to is theirs
		for _, edited := range []string{strings.Replace(body, "nothing has been published", "we open soon", 1), body + "<p>hello</p>\n", "<p>hello</p>\n" + body} {
			if IsPlaceholder(name, []byte(edited)) {
				t.Errorf("%s: an edited page passes for the placeholder", name)
			}
		}
		if IsPlaceholder("about.html", []byte(body)) {
			t.Error("only index files are placeholders")
		}
	}
	for php, want := range map[string]string{"": "index.html", "8.4": "index.php"} {
		name, body := placeholder("shop.com", php, true)
		if name != want || !strings.Contains(body, "<body></body>") || strings.Contains(body, "Hosted by") {
			t.Errorf("blank page %s:\n%s", name, body)
		}
		if !IsPlaceholder(name, []byte(body)) {
			t.Errorf("blank %s not recognised", name)
		}
	}
	// pages written by versions up to 0.3.1
	for name, body := range map[string]string{
		"index.html": "<!doctype html><title>shop.com</title><h1>shop.com</h1><p>Hosted by mycpanel.</p>\n",
		"index.php":  "<!doctype html><title>shop.com</title><h1>shop.com</h1>\n<p>Hosted by mycpanel, running PHP <?= htmlspecialchars(PHP_VERSION) ?>.</p>\n",
	} {
		if !IsPlaceholder(name, []byte(body)) {
			t.Errorf("old %s not recognised", name)
		}
	}
	if IsPlaceholder("index.html", []byte("<h1>My shop</h1><p>Hosted by mycpanel</p>")) {
		t.Error("someone's own small page passes for the placeholder")
	}
}
