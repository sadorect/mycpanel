package dns

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/execx"
)

// The tests run BIND's real named-checkzone / named-checkconf when they are
// on PATH (they are skipped otherwise); systemctl and rndc are recorded.

func needTool(t *testing.T, name string) {
	t.Helper()
	if _, err := exec.LookPath(name); err != nil {
		t.Skipf("%s not installed", name)
	}
}

type rig struct {
	m     *Manager
	dir   string
	calls []string
	fail  map[string]bool
}

func newRig(t *testing.T, sites ...string) *rig {
	t.Helper()
	dir := t.TempDir()
	r := &rig{dir: dir, fail: map[string]bool{}}
	etc := filepath.Join(dir, "etc", "bind")
	os.MkdirAll(etc, 0o755)
	os.WriteFile(filepath.Join(etc, "named.conf"), []byte(`options { directory "`+dir+`"; };
include "`+etc+`/named.conf.local";
`), 0o644)
	os.WriteFile(filepath.Join(etc, "named.conf.local"), []byte("//\n// Do any local configuration here\n//\n"), 0o644)
	r.m = &Manager{
		ZoneDir: filepath.Join(dir, "zones"), KeyDir: filepath.Join(dir, "zones", "keys"),
		ConfFile: filepath.Join(etc, "named.conf.mycpanel"), IncludeIn: filepath.Join(etc, "named.conf.local"),
		MainConf: filepath.Join(etc, "named.conf"), StateDir: filepath.Join(dir, "state"),
		Service: "named", CheckZone: []string{"named-checkzone"}, CheckConf: []string{"named-checkconf"}, Rndc: []string{"rndc"},
		Now: func() time.Time { return time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC) },
		Sites: func() ([]domains.Record, error) {
			var out []domains.Record
			for _, s := range sites {
				out = append(out, domains.Record{Domain: s, User: "shop"})
			}
			return out, nil
		},
	}
	r.m.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		call := name + " " + strings.Join(args, " ")
		r.calls = append(r.calls, call)
		for k := range r.fail {
			if strings.HasPrefix(call, k) {
				return []byte("simulated failure"), &execx.ExitError{Err: errors.New("exit status 1"), Stderr: "boom"}
			}
		}
		switch name {
		case "systemctl":
			return []byte("active\n"), nil
		case "rndc":
			return nil, nil
		}
		return execx.Exec(ctx, name, args...)
	}
	return r
}

func (r *rig) settings(t *testing.T, s Settings) {
	t.Helper()
	if s.Hostmaster == "" {
		s.Hostmaster = "hostmaster@host.example.net"
	}
	if _, err := r.m.SetSettings(SettingsSpec{Settings: s}); err != nil {
		t.Fatal(err)
	}
}

var twoNS = []NS{{Host: "ns1.host.example.net"}, {Host: "ns2.host.example.net"}}

func TestCreateZoneProducesAZoneBINDAccepts(t *testing.T) {
	needTool(t, "named-checkzone")
	needTool(t, "named-checkconf")
	r := newRig(t, "shop.com", "blog.shop.com")
	if _, err := r.m.Create(CreateSpec{Domain: "shop.com"}); err == nil || !strings.Contains(err.Error(), "name servers are not set") {
		t.Fatalf("zone before settings: %v", err)
	}
	r.settings(t, Settings{Nameservers: twoNS, IPv4: "203.0.113.5", IPv6: "2001:db8::5", Secondaries: []string{"198.51.100.7"}})
	if _, err := r.m.Create(CreateSpec{Domain: "other.com"}); domains.KindOf(err) != domains.KindNotFound {
		t.Fatalf("zone for a domain that is not a site: %v", err)
	}
	plan, err := r.m.Create(CreateSpec{Domain: "shop.com", DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(r.m.zoneFile("shop.com")); err == nil {
		t.Fatal("dry run wrote the zone")
	}
	if !strings.Contains(plan.Config, "blog\t\tIN\tA\t203.0.113.5") || !strings.Contains(plan.Config, "www.blog\t\tIN\tAAAA\t2001:db8::5") {
		t.Errorf("subdomain sites get addresses:\n%s", plan.Config)
	}
	res, err := r.m.Create(CreateSpec{Domain: "shop.com"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "created" || res.Zone == nil || len(res.Zone.Managed) != 2 {
		t.Fatalf("%+v", res)
	}
	zone, _ := os.ReadFile(r.m.zoneFile("shop.com"))
	for _, want := range []string{"SOA\tns1.host.example.net. hostmaster.host.example.net.", "2026121000 ; serial", "@\t\tIN\tNS\tns2.host.example.net.", "www\t\tIN\tA\t203.0.113.5"} {
		if !strings.Contains(string(zone), want) {
			t.Errorf("zone lacks %q:\n%s", want, zone)
		}
	}
	conf, _ := os.ReadFile(r.m.ConfFile)
	for _, want := range []string{`zone "shop.com"`, "type primary;", "allow-transfer { 198.51.100.7; };", "also-notify { 198.51.100.7; };", "notify explicit;"} {
		if !strings.Contains(string(conf), want) {
			t.Errorf("conf lacks %q:\n%s", want, conf)
		}
	}
	local, _ := os.ReadFile(r.m.IncludeIn)
	if strings.Count(string(local), "named.conf.mycpanel") != 1 || !strings.HasPrefix(string(local), "//\n// Do any") {
		t.Errorf("include line: %s", local)
	}
	// a second zone: the include is not repeated, reconfig loads it
	r.calls = nil
	other := newRigSites(r, "shop.com", "blog.shop.com", "two.org")
	if _, err := other.Create(CreateSpec{Domain: "two.org"}); err != nil {
		t.Fatal(err)
	}
	local, _ = os.ReadFile(r.m.IncludeIn)
	if strings.Count(string(local), "named.conf.mycpanel") != 1 {
		t.Errorf("include repeated: %s", local)
	}
	if !hasCall(r.calls, "rndc reconfig") || hasCall(r.calls, "rndc reload") {
		t.Errorf("new zone: %v", r.calls)
	}
}

func newRigSites(r *rig, sites ...string) *Manager {
	r.m.Sites = func() ([]domains.Record, error) {
		var out []domains.Record
		for _, s := range sites {
			out = append(out, domains.Record{Domain: s, User: "shop"})
		}
		return out, nil
	}
	return r.m
}

func hasCall(calls []string, prefix string) bool {
	for _, c := range calls {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

func TestRecordsAreValidatedAndBINDReadsThemBack(t *testing.T) {
	needTool(t, "named-checkzone")
	needTool(t, "named-compilezone")
	r := newRig(t, "shop.com")
	r.settings(t, Settings{Nameservers: twoNS, IPv4: "203.0.113.5"})
	if _, err := r.m.Create(CreateSpec{Domain: "shop.com"}); err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("k", 300) + `"quoted" \ end`
	recs := []Record{
		{Name: "@", Type: "MX", Priority: 10, Value: "Mail.Shop.com."},
		{Name: "mail.shop.com", Type: "A", Value: "203.0.113.9", TTL: 300},
		{Name: "files", Type: "CNAME", Value: "cdn.example.org"},
		{Name: "@", Type: "TXT", Value: long},
		{Name: "_sip._tcp", Type: "SRV", Priority: 10, Weight: 5, Port: 5060, Value: "sip.shop.com"},
		{Name: "_xmpp._tcp", Type: "SRV", Value: "."},
		{Name: "@", Type: "CAA", Tag: "issue", Value: "letsencrypt.org"},
		{Name: "dev", Type: "NS", Value: "ns.elsewhere.net"},
		{Name: "*.apps", Type: "AAAA", Value: "2001:DB8::1"},
	}
	res, err := r.m.SetRecords(RecordsSpec{Domain: "shop.com", Records: recs})
	if err != nil {
		t.Fatal(err)
	}
	if !hasCall(r.calls, "rndc reload shop.com") {
		t.Errorf("records change reloads the zone: %v", r.calls)
	}
	var mx Record
	for _, x := range res.Zone.Records {
		if x.Type == "MX" {
			mx = x
		}
		if x.ID == "" {
			t.Error("new records get ids")
		}
	}
	if mx.Value != "mail.shop.com" || mx.Name != "@" {
		t.Errorf("normalized MX: %+v", mx)
	}
	out, err := exec.Command("named-compilezone", "-q", "-o", "-", "shop.com", r.m.zoneFile("shop.com")).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	canon := string(out)
	for _, want := range []string{"files.shop.com.", "CNAME\tcdn.example.org.", "SRV\t10 5 5060 sip.shop.com.", "SRV\t0 0 0 .", `CAA	0 issue "letsencrypt.org"`, "*.apps.shop.com.", "AAAA\t2001:db8::1", `\"quoted\" \\ end"`, "dev.shop.com."} {
		if !strings.Contains(canon, want) {
			t.Errorf("BIND's view lacks %q:\n%s", want, canon)
		}
	}
	// the 300+ character TXT was split into strings BIND accepts
	if !strings.Contains(canon, `" "`) {
		t.Errorf("long TXT not split:\n%s", canon)
	}

	bad := []struct {
		rec  Record
		want string
	}{
		{Record{Name: "@", Type: "CNAME", Value: "x.org"}, "cannot be at the zone itself"},
		{Record{Name: "w", Type: "A", Value: "2001:db8::1"}, "IPv4"},
		{Record{Name: "w", Type: "AAAA", Value: "::ffff:1.2.3.4"}, "IPv6"},
		{Record{Name: "w", Type: "MX", Value: "1.2.3.4"}, "IP address"},
		{Record{Name: "w", Type: "MX", Value: "mail"}, "full host name"},
		{Record{Name: "w..x", Type: "A", Value: "1.2.3.4"}, "not valid"},
		{Record{Name: "a.*", Type: "A", Value: "1.2.3.4"}, "not valid"},
		{Record{Name: "@", Type: "NS", Value: "ns.x.org"}, "delegate"},
		{Record{Name: "sip", Type: "SRV", Value: "x.org"}, "_service._protocol"},
		{Record{Name: "@", Type: "CAA", Tag: "issue", Value: `a"b`}, "quotes"},
		{Record{Name: "@", Type: "TXT", Value: "a\nb"}, "printable"},
		{Record{Name: "w", Type: "A", Value: "1.2.3.4", TTL: 5}, "TTL"},
		{Record{Name: "w", Type: "PTR", Value: "x.org"}, "not supported"},
	}
	for _, b := range bad {
		if _, err := r.m.SetRecords(RecordsSpec{Domain: "shop.com", Records: []Record{b.rec}}); err == nil || !strings.Contains(err.Error(), b.want) {
			t.Errorf("%+v: got %v, want %q", b.rec, err, b.want)
		}
	}
	if _, err := r.m.SetRecords(RecordsSpec{Domain: "shop.com", Records: []Record{{Name: "x", Type: "CNAME", Value: "a.org"}, {Name: "x", Type: "TXT", Value: "hi"}}}); err == nil || !strings.Contains(err.Error(), "no other records") {
		t.Errorf("CNAME exclusivity: %v", err)
	}
	if _, err := r.m.SetRecords(RecordsSpec{Domain: "shop.com", Records: []Record{{ID: "deadbeef", Name: "x", Type: "A", Value: "1.2.3.4"}}}); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Errorf("unknown id: %v", err)
	}
}

func TestFailedCheckRestoresEverything(t *testing.T) {
	needTool(t, "named-checkzone")
	needTool(t, "named-checkconf")
	r := newRig(t, "shop.com")
	r.settings(t, Settings{Nameservers: twoNS, IPv4: "203.0.113.5"})
	if _, err := r.m.Create(CreateSpec{Domain: "shop.com"}); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(r.m.zoneFile("shop.com"))
	stBefore, _ := os.ReadFile(r.m.statePath("shop.com"))
	r.fail["rndc reload"] = true
	if _, err := r.m.SetRecords(RecordsSpec{Domain: "shop.com", Records: []Record{{Name: "x", Type: "A", Value: "192.0.2.1"}}}); err == nil {
		t.Fatal("reload failure must fail the change")
	}
	after, _ := os.ReadFile(r.m.zoneFile("shop.com"))
	stAfter, _ := os.ReadFile(r.m.statePath("shop.com"))
	if string(before) != string(after) || string(stBefore) != string(stAfter) {
		t.Error("zone file or record not restored")
	}
	// BIND's checker rejecting the zone: a file not written by us is refused,
	// and a broken zone (forced by an out-of-zone glue need) is caught
	delete(r.fail, "rndc reload")
	r.fail["named-checkzone"] = true
	_, err := r.m.SetRecords(RecordsSpec{Domain: "shop.com", Records: []Record{{Name: "x", Type: "A", Value: "192.0.2.1"}}})
	var cte *domains.ConfigTestError
	if !errors.As(err, &cte) {
		t.Fatalf("want a config test error, got %v", err)
	}
	after, _ = os.ReadFile(r.m.zoneFile("shop.com"))
	if string(before) != string(after) {
		t.Error("zone not restored after a failed check")
	}
}

func TestNameServersInsideTheZoneNeedGlue(t *testing.T) {
	needTool(t, "named-checkzone")
	needTool(t, "named-checkconf")
	r := newRig(t, "host.example.net")
	r.settings(t, Settings{Nameservers: twoNS, IPv4: "203.0.113.5"})
	if _, err := r.m.Create(CreateSpec{Domain: "host.example.net"}); err == nil || !strings.Contains(err.Error(), "must hold its address") {
		t.Fatalf("glue missing: %v", err)
	}
	r.settings(t, Settings{Nameservers: []NS{{Host: "ns1.host.example.net", IPv4: "203.0.113.5"}, {Host: "ns2.host.example.net", IPv4: "198.51.100.7", IPv6: "2001:db8::7"}}, IPv4: "203.0.113.5"})
	res, err := r.m.Create(CreateSpec{Domain: "host.example.net"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Zone.Managed) != 5 {
		t.Errorf("2 NS + 3 glue records: %+v", res.Zone.Managed)
	}
	if _, err := r.m.SetRecords(RecordsSpec{Domain: "host.example.net", Records: []Record{{Name: "ns1", Type: "CNAME", Value: "x.org"}}}); err == nil || !strings.Contains(err.Error(), "name server address") {
		t.Errorf("CNAME over glue: %v", err)
	}
}

func TestContributedRecordsAndOverrides(t *testing.T) {
	needTool(t, "named-checkzone")
	needTool(t, "named-checkconf")
	r := newRig(t, "shop.com")
	mailOn := true
	r.m.Contrib = func(zone string) []Record {
		if !mailOn {
			return nil
		}
		return []Record{
			{Name: "@", Type: "MX", Priority: 10, Value: "mail.host.example.net", Managed: "mail"},
			{Name: "@", Type: "TXT", Value: "v=spf1 mx ~all", Managed: "mail"},
			{Name: "_dmarc", Type: "TXT", Value: "v=DMARC1; p=none", Managed: "mail"},
		}
	}
	r.settings(t, Settings{Nameservers: twoNS, IPv4: "203.0.113.5"})
	if _, err := r.m.Create(CreateSpec{Domain: "shop.com"}); err != nil {
		t.Fatal(err)
	}
	zone, _ := os.ReadFile(r.m.zoneFile("shop.com"))
	if !strings.Contains(string(zone), "MX\t10 mail.host.example.net.") || !strings.Contains(string(zone), `"v=spf1 mx ~all"`) {
		t.Fatalf("contributed records missing:\n%s", zone)
	}
	// the owner's own SPF replaces the panel's; an unrelated TXT does not
	if _, err := r.m.SetRecords(RecordsSpec{Domain: "shop.com", Records: []Record{
		{Name: "@", Type: "TXT", Value: "v=spf1 include:_spf.google.com ~all"},
		{Name: "@", Type: "TXT", Value: "google-site-verification=abc"},
	}}); err != nil {
		t.Fatal(err)
	}
	zone, _ = os.ReadFile(r.m.zoneFile("shop.com"))
	if strings.Contains(string(zone), `"v=spf1 mx ~all"`) || !strings.Contains(string(zone), "_spf.google.com") || !strings.Contains(string(zone), "v=DMARC1") {
		t.Errorf("override:\n%s", zone)
	}
	// Refresh: unchanged records do not bump the serial; changes do
	v1, _ := r.m.View("shop.com")
	if err := r.m.Refresh("shop.com"); err != nil {
		t.Fatal(err)
	}
	v2, _ := r.m.View("shop.com")
	if v1.Serial != v2.Serial {
		t.Error("refresh without changes bumped the serial")
	}
	mailOn = false
	if err := r.m.Refresh("shop.com"); err != nil {
		t.Fatal(err)
	}
	v3, _ := r.m.View("shop.com")
	zone, _ = os.ReadFile(r.m.zoneFile("shop.com"))
	if v3.Serial <= v2.Serial || strings.Contains(string(zone), "DMARC") {
		t.Errorf("refresh after mail was turned off: serial %d→%d\n%s", v2.Serial, v3.Serial, zone)
	}
	if err := r.m.Refresh("not-hosted.org"); err != nil {
		t.Errorf("refresh of a zone not hosted here: %v", err)
	}
}

func TestDNSSECAndDeletion(t *testing.T) {
	needTool(t, "named-checkzone")
	needTool(t, "named-checkconf")
	r := newRig(t, "shop.com")
	r.settings(t, Settings{Nameservers: twoNS, IPv4: "203.0.113.5"})
	if _, err := r.m.Create(CreateSpec{Domain: "shop.com"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.SetDNSSEC(DNSSECSpec{Domain: "shop.com", Enable: true}); err != nil {
		t.Fatal(err)
	}
	conf, _ := os.ReadFile(r.m.ConfFile)
	if !strings.Contains(string(conf), "dnssec-policy default;") || !strings.Contains(string(conf), "inline-signing yes;") {
		t.Errorf("signed zone conf:\n%s", conf)
	}
	if _, err := r.m.SetDNSSEC(DNSSECSpec{Domain: "shop.com", Enable: false}); err != nil {
		t.Fatal(err)
	}
	conf, _ = os.ReadFile(r.m.ConfFile)
	if !strings.Contains(string(conf), "dnssec-policy insecure;") {
		t.Errorf("turning DNSSEC off goes through the insecure policy:\n%s", conf)
	}
	os.WriteFile(filepath.Join(r.m.ZoneDir, "shop.com.zone.jnl"), []byte("j"), 0o644)
	os.WriteFile(filepath.Join(r.m.KeyDir, "Kshop.com.+013+12345.key"), []byte("k"), 0o644)
	res, err := r.m.Delete(DeleteSpec{Domain: "shop.com"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "deleted" || r.m.Hosted("shop.com") {
		t.Fatalf("%+v", res)
	}
	conf, _ = os.ReadFile(r.m.ConfFile)
	if strings.Contains(string(conf), "shop.com") {
		t.Errorf("zone still listed:\n%s", conf)
	}
	left, _ := filepath.Glob(filepath.Join(r.m.ZoneDir, "shop.com*"))
	keys, _ := filepath.Glob(filepath.Join(r.m.KeyDir, "K*"))
	kept, _ := filepath.Glob(filepath.Join(r.m.StateDir, "removed", "shop.com-*", "*"))
	if len(left) != 0 || len(keys) != 0 || len(kept) != 3 {
		t.Errorf("left %v keys %v kept %v", left, keys, kept)
	}
}

func TestSettingsChangeRewritesZones(t *testing.T) {
	needTool(t, "named-checkzone")
	needTool(t, "named-checkconf")
	r := newRig(t, "shop.com")
	r.settings(t, Settings{Nameservers: twoNS, IPv4: "203.0.113.5"})
	if _, err := r.m.Create(CreateSpec{Domain: "shop.com"}); err != nil {
		t.Fatal(err)
	}
	r.settings(t, Settings{Nameservers: []NS{{Host: "a.dns.example"}, {Host: "b.dns.example"}}, IPv4: "203.0.113.5", TTL: 600})
	zone, _ := os.ReadFile(r.m.zoneFile("shop.com"))
	if !strings.Contains(string(zone), "NS\ta.dns.example.") || strings.Contains(string(zone), "ns1.host") || !strings.Contains(string(zone), "$TTL 600") || !strings.Contains(string(zone), "2026121001 ; serial") {
		t.Errorf("rewritten zone:\n%s", zone)
	}
	for _, bad := range []Settings{
		{Hostmaster: "h@x.org"},
		{Nameservers: []NS{{Host: "ns1"}}, Hostmaster: "h@x.org"},
		{Nameservers: []NS{{Host: "ns1.x.org", IPv4: "::1"}}, Hostmaster: "h@x.org"},
		{Nameservers: []NS{{Host: "ns1.x.org"}}, Hostmaster: "not an address"},
		{Nameservers: []NS{{Host: "ns1.x.org"}}, Hostmaster: "h@x.org", Secondaries: []string{"10.0.0.0/8"}},
		{Nameservers: []NS{{Host: "ns1.x.org"}}, Hostmaster: "h@x.org", TTL: 10},
	} {
		if _, err := r.m.SetSettings(SettingsSpec{Settings: bad}); domains.KindOf(err) != domains.KindInvalid {
			t.Errorf("%+v accepted: %v", bad, err)
		}
	}
}

func TestSerialAndRname(t *testing.T) {
	day := time.Date(2026, 12, 10, 23, 0, 0, 0, time.UTC)
	if s := nextSerial(0, day); s != 2026121000 {
		t.Error(s)
	}
	if s := nextSerial(2026121007, day); s != 2026121008 {
		t.Error(s)
	}
	if s := nextSerial(2027010100, day); s != 2027010101 {
		t.Error("serial never goes backwards:", s)
	}
	if r := rname("first.last@example.com"); r != `first\.last.example.com.` {
		t.Error(r)
	}
}

func TestDSMatchesBIND(t *testing.T) {
	needTool(t, "dnssec-keygen")
	needTool(t, "dnssec-dsfromkey")
	dir := t.TempDir()
	out, err := exec.Command("dnssec-keygen", "-K", dir, "-a", "ECDSAP256SHA256", "-f", "KSK", "-q", "shop.com").CombinedOutput()
	if err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if out, err := exec.Command("dnssec-keygen", "-K", dir, "-a", "ECDSAP256SHA256", "-q", "shop.com").CombinedOutput(); err != nil {
		t.Fatalf("ZSK: %v %s", err, out)
	}
	keyFile := filepath.Join(dir, strings.TrimSpace(string(out))+".key")
	want, err := exec.Command("dnssec-dsfromkey", "-2", keyFile).CombinedOutput()
	if err != nil {
		t.Fatalf("%v %s", err, want)
	}
	got, err := DSRecords(dir, "shop.com")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || strings.Join(strings.Fields(got[0]), " ") != strings.Join(strings.Fields(string(want)), " ") {
		t.Errorf("ours %q\nBIND %q", got, want)
	}
}

func TestZonesForAliases(t *testing.T) {
	r := newRig(t)
	run := r.m.Run
	r.m.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if strings.HasPrefix(name, "named-check") {
			return nil, nil // BIND's parsing is covered by the tests above
		}
		return run(ctx, name, args...)
	}
	r.m.Sites = func() ([]domains.Record, error) {
		return []domains.Record{{Domain: "shop.com", User: "shop", Aliases: []string{"shop.net", "store.shop.org"}}, {Domain: "shop.org", User: "shop"}}, nil
	}
	r.settings(t, Settings{Nameservers: twoNS, IPv4: "203.0.113.5"})
	// an alias's zone belongs to its site's account
	if site, err := r.m.site("shop.net"); err != nil || site == nil || site.Domain != "shop.com" {
		t.Fatalf("%+v %v", site, err)
	}
	if _, err := r.m.Create(CreateSpec{Domain: "shop.net", DryRun: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.Create(CreateSpec{Domain: "other.net", DryRun: true}); domains.KindOf(err) != domains.KindNotFound {
		t.Fatalf("not an alias: %v", err)
	}
	// a zone holding an alias gets addresses for it
	plan, err := r.m.Create(CreateSpec{Domain: "shop.org", DryRun: true})
	if err != nil || !strings.Contains(plan.Config, "store\t\tIN\tA\t203.0.113.5") || !strings.Contains(plan.Config, "www.store\t\tIN\tA\t203.0.113.5") {
		t.Fatalf("%v\n%s", err, plan.Config)
	}
}
