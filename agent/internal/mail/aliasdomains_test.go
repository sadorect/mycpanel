package mail

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sadorect/mycpanel/agent/internal/domains"
)

func TestAliasDomainsReceiveMail(t *testing.T) {
	r := newRig(t)
	aliases := []string{"shop.net"}
	r.m.Sites = func() ([]domains.Record, error) {
		return []domains.Record{{Domain: "shop.com", User: "shop", Aliases: aliases}, {Domain: "blog.org", User: "shop"}}, nil
	}
	hosted := map[string]bool{"shop.net": true}
	r.m.ZoneHosted = func(d string) bool { return hosted[d] }
	r.setup(t)
	if _, err := r.m.EnableDomain(DomainSpec{Domain: "shop.com"}); err != nil {
		t.Fatal(err)
	}
	for _, l := range []string{"info", "sales"} {
		if _, err := r.m.CreateMailbox(MailboxSpec{Domain: "shop.com", Local: l}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.m.SetAliases(AliasesSpec{Domain: "shop.com", Aliases: []Alias{{Local: "team", To: []string{"info@shop.com", "sales@shop.com"}}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.SetAliasMail(AliasMailSpec{Domain: "blog.org", Enabled: true}); err == nil {
		t.Error("blog.org is not a mail domain, and has no aliases")
	}
	if len(r.m.Contrib("shop.net")) != 0 {
		t.Error("an alias gets no mail records until it receives mail")
	}
	maps := r.m.MapDir
	if got := lookup(t, filepath.Join(maps, "domains"), "shop.net"); got != "" {
		t.Fatal("alias accepted before it was turned on")
	}

	plan, err := r.m.SetAliasMail(AliasMailSpec{Domain: "shop.com", Enabled: true, DryRun: true})
	if err != nil || plan.Status != "planned" || !strings.Contains(strings.Join(plan.Steps, "\n"), "zone of shop.net") {
		t.Fatal(err, plan)
	}
	r.refresh = nil
	if _, err := r.m.SetAliasMail(AliasMailSpec{Domain: "shop.com", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ table, key, want string }{
		{"domains", "shop.net", "OK"},
		{"aliases", "info@shop.net", "info@shop.com"},
		{"aliases", "team@shop.net", "team@shop.com"},
		{"aliases", "@shop.net", ""}, // no wildcard: unknown addresses are refused
		{"aliases", "team@shop.com", "info@shop.com,sales@shop.com"},
	} {
		if got := lookup(t, filepath.Join(maps, c.table), c.key); got != c.want {
			t.Errorf("%s[%s] = %q, want %q", c.table, c.key, got, c.want)
		}
	}
	if !slices.Contains(r.refresh, "shop.net") {
		t.Error("the alias's hosted zone was not refreshed", r.refresh)
	}
	recs := r.m.Contrib("shop.net")
	if len(recs) != 2 || recs[0].Type != "MX" || recs[0].Value != "mail.shop.com" || recs[1].Value != "v=spf1 mx ~all" {
		t.Errorf("alias records %+v", recs)
	}
	v, err := r.m.View("shop.com")
	if err != nil || !v.AliasMail || len(v.AliasZones) != 1 || !v.AliasZones[0].ZoneHosted || !slices.Equal(v.SiteAliases, []string{"shop.net"}) {
		t.Fatalf("%v %+v", err, v)
	}

	// a catch-all extends to the aliases
	if _, err := r.m.SetAliases(AliasesSpec{Domain: "shop.com", Aliases: []Alias{{Local: "*", To: []string{"info@shop.com"}}}}); err != nil {
		t.Fatal(err)
	}
	if got := lookup(t, filepath.Join(maps, "aliases"), "@shop.net"); got != "@shop.com" {
		t.Errorf("catch-all at the alias = %q", got)
	}

	// the site's aliases change: the tables and the zones that came or went follow
	before := aliases
	aliases = []string{"shop.co.uk"}
	r.refresh = nil
	if err := r.m.SiteAliasesChanged("shop.com", before); err != nil {
		t.Fatal(err)
	}
	if lookup(t, filepath.Join(maps, "domains"), "shop.net") != "" || lookup(t, filepath.Join(maps, "aliases"), "info@shop.co.uk") != "info@shop.com" {
		t.Error("tables did not follow the site's aliases")
	}
	if !slices.Contains(r.refresh, "shop.net") || slices.Contains(r.refresh, "shop.co.uk") {
		t.Error("refreshed", r.refresh, "(shop.co.uk's zone is not hosted here)")
	}

	if _, err := r.m.SetAliasMail(AliasMailSpec{Domain: "shop.com", Enabled: false}); err != nil {
		t.Fatal(err)
	}
	if lookup(t, filepath.Join(maps, "domains"), "shop.co.uk") != "" {
		t.Error("alias still accepted after turning it off")
	}
}
