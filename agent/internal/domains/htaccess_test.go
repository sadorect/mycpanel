package domains

import (
	"os"
	"strings"
	"testing"
)

func TestHtaccessIsPerSite(t *testing.T) {
	m, h, _ := newManager(t, "apache")
	for _, s := range []CreateSpec{{Domain: "one.com", User: "shop", PHP: "8.3"}, {Domain: "two.com", User: "other", PHP: "8.3"}} {
		if _, err := m.Create(s); err != nil {
			t.Fatal(err)
		}
	}
	on := func(domain string) bool {
		t.Helper()
		conf, _ := m.confPaths(domain)
		b, err := os.ReadFile(conf)
		if err != nil {
			t.Fatal(err)
		}
		rec, err := m.Get(domain)
		if err != nil {
			t.Fatal(err)
		}
		reads := strings.Contains(string(b), "AllowOverride AuthConfig")
		if reads != rec.Htaccess {
			t.Errorf("%s: config says %v, the record %v", domain, reads, rec.Htaccess)
		}
		return reads
	}
	if on("one.com") || on("two.com") {
		t.Fatal("on for a new site")
	}

	h.testFails = true
	if _, err := m.SetHtaccess(HtaccessSpec{Domain: "one.com", On: true}); err == nil {
		t.Error("want the config test's error")
	}
	h.testFails = false
	if on("one.com") {
		t.Error("a refused change was not undone")
	}
	if res, err := m.SetHtaccess(HtaccessSpec{Domain: "one.com", On: true, DryRun: true}); err != nil || res.Status != "planned" || on("one.com") {
		t.Errorf("dry run: %+v %v", res, err)
	}

	if res, err := m.SetHtaccess(HtaccessSpec{Domain: "one.com", On: true}); err != nil || res.Status != "updated" {
		t.Fatalf("%+v %v", res, err)
	}
	if !on("one.com") || on("two.com") {
		t.Error("want it on for one.com only")
	}
	if res, err := m.SetHtaccess(HtaccessSpec{Domain: "one.com", On: true}); err != nil || res.Status != "unchanged" {
		t.Errorf("again: %+v %v", res, err)
	}

	// other changes, and an update of the agent, keep it
	if _, err := m.SetRules(RulesSpec{Domain: "one.com", Rules: Rules{Redirects: []Redirect{{From: "/old", To: "/new"}}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Update(UpdateSpec{Domain: "one.com", PHP: "", WebDir: "web"}); err != nil {
		t.Fatal(err)
	}
	if res, err := m.RefreshSites(); err != nil || res != nil {
		t.Errorf("refresh: %+v %v", res, err)
	}
	if !on("one.com") {
		t.Error("lost by another change")
	}

	if _, err := m.SetHtaccess(HtaccessSpec{Domain: "one.com"}); err != nil || on("one.com") {
		t.Errorf("off: %v", err)
	}
	if _, err := m.SetHtaccess(HtaccessSpec{Domain: "nope.com", On: true}); KindOf(err) != KindNotFound {
		t.Errorf("unknown site: %v", err)
	}
}

func TestHtaccessNeedsApache(t *testing.T) {
	m, _, _ := newManager(t, "nginx")
	if _, err := m.Create(CreateSpec{Domain: "one.com", User: "shop"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SetHtaccess(HtaccessSpec{Domain: "one.com", On: true}); KindOf(err) != KindInvalid {
		t.Errorf("nginx: %v", err)
	}
	if res, err := m.SetHtaccess(HtaccessSpec{Domain: "one.com"}); err != nil || res.Status != "unchanged" {
		t.Errorf("off on nginx: %+v %v", res, err)
	}
}
