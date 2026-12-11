package dnsprov

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

const cfToken = "cf_test_token_abcdefghijklmnop"

// fakeCF is a minimal Cloudflare v4 API holding example.com.
type fakeCF struct {
	mu   sync.Mutex
	recs map[string]map[string]string // id -> name/content
	n    int
}

func (f *fakeCF) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	reply := func(ok bool, result any) {
		json.NewEncoder(w).Encode(map[string]any{"success": ok, "errors": []any{}, "result": result})
	}
	if r.Header.Get("Authorization") != "Bearer "+cfToken {
		w.WriteHeader(403)
		json.NewEncoder(w).Encode(map[string]any{"success": false, "errors": []any{map[string]any{"code": 9109, "message": "Invalid access token"}}})
		return
	}
	switch {
	case r.Method == "GET" && r.URL.Path == "/zones":
		var out []any
		if n := r.URL.Query().Get("name"); n == "example.com" || n == "" {
			out = append(out, map[string]string{"id": "z1", "name": "example.com"})
		}
		reply(true, out)
	case r.Method == "GET" && r.URL.Path == "/zones/z1/dns_records":
		var out []any
		for id, rec := range f.recs {
			if rec["name"] == r.URL.Query().Get("name") {
				out = append(out, map[string]string{"id": id, "content": rec["content"]})
			}
		}
		reply(true, out)
	case r.Method == "POST" && r.URL.Path == "/zones/z1/dns_records":
		var rec map[string]any
		json.NewDecoder(r.Body).Decode(&rec)
		f.n++
		id := "r" + string(rune('0'+f.n))
		f.recs[id] = map[string]string{"name": rec["name"].(string), "content": rec["content"].(string)}
		reply(true, map[string]string{"id": id})
	case r.Method == "DELETE" && strings.HasPrefix(r.URL.Path, "/zones/z1/dns_records/"):
		delete(f.recs, strings.TrimPrefix(r.URL.Path, "/zones/z1/dns_records/"))
		reply(true, nil)
	default:
		w.WriteHeader(404)
		reply(false, nil)
	}
}

func (f *fakeCF) values(name string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.recs {
		if r["name"] == name {
			out = append(out, r["content"])
		}
	}
	slices.Sort(out)
	return out
}

// fakeR53 holds example.org and checks every request is signed.
type fakeR53 struct {
	mu   sync.Mutex
	sets map[string][]string
	seen []string
}

func (f *fakeR53) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=AKIATESTACCESSKEY1/") || !strings.Contains(auth, "/us-east-1/route53/aws4_request") {
		w.WriteHeader(403)
		io.WriteString(w, `<ErrorResponse><Error><Code>InvalidClientTokenId</Code><Message>The security token included in the request is invalid.</Message></Error></ErrorResponse>`)
		return
	}
	switch {
	case r.Method == "GET" && r.URL.Path == "/2013-04-01/hostedzone":
		io.WriteString(w, `<ListHostedZonesResponse><HostedZones/></ListHostedZonesResponse>`)
	case r.Method == "GET" && r.URL.Path == "/2013-04-01/hostedzonesbyname":
		dn := r.URL.Query().Get("dnsname")
		io.WriteString(w, `<ListHostedZonesByNameResponse><HostedZones>`)
		if dn == "example.org" {
			io.WriteString(w, `<HostedZone><Id>/hostedzone/Z123</Id><Name>example.org.</Name><Config><PrivateZone>false</PrivateZone></Config></HostedZone>`)
		}
		io.WriteString(w, `<HostedZone><Id>/hostedzone/Z999</Id><Name>zzz.net.</Name></HostedZone></HostedZones></ListHostedZonesByNameResponse>`)
	case r.Method == "GET" && r.URL.Path == "/2013-04-01/hostedzone/Z123/rrset":
		n := r.URL.Query().Get("name")
		io.WriteString(w, `<ListResourceRecordSetsResponse><ResourceRecordSets>`)
		if vs, ok := f.sets[n]; ok {
			io.WriteString(w, `<ResourceRecordSet><Name>`+n+`</Name><Type>TXT</Type><TTL>60</TTL><ResourceRecords>`)
			for _, v := range vs {
				io.WriteString(w, `<ResourceRecord><Value>`+v+`</Value></ResourceRecord>`)
			}
			io.WriteString(w, `</ResourceRecords></ResourceRecordSet>`)
		}
		io.WriteString(w, `</ResourceRecordSets></ListResourceRecordSetsResponse>`)
	case r.Method == "POST" && r.URL.Path == "/2013-04-01/hostedzone/Z123/rrset":
		var req struct {
			Changes []struct {
				Action string   `xml:"Action"`
				Set    r53RRSet `xml:"ResourceRecordSet"`
			} `xml:"ChangeBatch>Changes>Change"`
		}
		if err := xml.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(400)
			return
		}
		for _, c := range req.Changes {
			f.seen = append(f.seen, c.Action)
			if c.Action == "DELETE" {
				delete(f.sets, c.Set.Name)
			} else {
				f.sets[c.Set.Name] = c.Set.Values
			}
		}
		io.WriteString(w, `<ChangeResourceRecordSetsResponse><ChangeInfo><Status>PENDING</Status></ChangeInfo></ChangeResourceRecordSetsResponse>`)
	default:
		w.WriteHeader(404)
	}
}

// fakeLocal is the DNS hosting here, holding hosted.net.
type fakeLocal struct {
	got []map[string][]string
}

func (l *fakeLocal) ZoneOf(name string) string {
	if name == "hosted.net" || strings.HasSuffix(name, ".hosted.net") {
		return "hosted.net"
	}
	return ""
}

func (l *fakeLocal) PublishChallenges(_ context.Context, r map[string][]string) error {
	l.got = append(l.got, r)
	return nil
}

func rig(t *testing.T) (*Manager, *fakeCF, *fakeR53, *fakeLocal, *[]string) {
	cf := &fakeCF{recs: map[string]map[string]string{"old": {"name": "_acme-challenge.example.com", "content": `"stale"`}}}
	r53 := &fakeR53{sets: map[string][]string{}}
	cs, rs := httptest.NewServer(cf), httptest.NewServer(r53)
	t.Cleanup(cs.Close)
	t.Cleanup(rs.Close)
	local := &fakeLocal{}
	var waited []string
	m := &Manager{Path: filepath.Join(t.TempDir(), "dns-providers.json"), CloudflareURL: cs.URL, Route53URL: rs.URL, Local: local,
		LookupCNAME: func(_ context.Context, name string) (string, error) {
			if name == "_acme-challenge.cname.example" {
				return "_acme-challenge.cname-example.hosted.net.", nil
			}
			if name == "_acme-challenge.sneaky.example" {
				return "www.hosted.net.", nil
			}
			return name + ".", nil
		},
		Wait: func(_ context.Context, zone, name string, values []string) error {
			waited = append(waited, zone+" "+name)
			return nil
		}}
	return m, cf, r53, local, &waited
}

func TestAccountsAreCheckedAndSecretsKept(t *testing.T) {
	m, _, _, _, _ := rig(t)
	if _, err := m.Add(AddSpec{Kind: KindCloudflare, Name: "CF", Token: "wrong_token_abcdefghijklmn"}); err == nil || !strings.Contains(err.Error(), "Invalid access token") {
		t.Fatalf("bad token accepted: %v", err)
	}
	if _, err := m.Add(AddSpec{Kind: KindCloudflare, Name: "CF", Token: "short"}); err == nil {
		t.Fatal("malformed token accepted")
	}
	a, err := m.Add(AddSpec{Kind: KindCloudflare, Name: "CF", Token: cfToken})
	if err != nil || a.Token != "" || a.Secret != "set" {
		t.Fatalf("%+v %v", a, err)
	}
	if _, err := m.Add(AddSpec{Kind: KindCloudflare, Name: "cf", Token: cfToken}); err == nil {
		t.Fatal("duplicate name accepted")
	}
	if _, err := m.Add(AddSpec{Kind: KindRoute53, Name: "AWS", AccessKey: "AKIAWRONGKEY12345", SecretKey: "abcdefghijklmnopqrstuvwxyz0123456789ABCD"}); err == nil || !strings.Contains(err.Error(), "security token") {
		t.Fatalf("bad AWS key accepted: %v", err)
	}
	if _, err := m.Add(AddSpec{Kind: KindRoute53, Name: "AWS", AccessKey: "AKIATESTACCESSKEY1", SecretKey: "abcdefghijklmnopqrstuvwxyz0123456789ABCD"}); err != nil {
		t.Fatal(err)
	}
	list, _ := m.List()
	b, _ := json.Marshal(list)
	if len(list) != 2 || strings.Contains(string(b), cfToken) || strings.Contains(string(b), "abcdefghijklmnopqrstuvwxyz") || list[1].AccessKey != "AKIA**************" {
		t.Fatalf("listing leaks or is wrong: %s", b)
	}
	st, _ := os.Stat(m.Path)
	if st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", st.Mode())
	}
	if err := m.Remove(list[0].ID); err != nil {
		t.Fatal(err)
	}
	if list, _ := m.List(); len(list) != 1 || list[0].Kind != KindRoute53 {
		t.Fatalf("%+v", list)
	}
}

func TestChallengesGoWhereEachZoneLives(t *testing.T) {
	m, cf, r53, local, waited := rig(t)
	if _, err := m.Add(AddSpec{Kind: KindCloudflare, Name: "CF", Token: cfToken}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Add(AddSpec{Kind: KindRoute53, Name: "AWS", AccessKey: "AKIATESTACCESSKEY1", SecretKey: "abcdefghijklmnopqrstuvwxyz0123456789ABCD"}); err != nil {
		t.Fatal(err)
	}
	for d, want := range map[string]string{"example.com": "Cloudflare account CF", "*.www.example.com": "Cloudflare account CF", "shop.example.org": "Route 53 account AWS",
		"hosted.net": "the zone is hosted here", "cname.example": "CNAME to _acme-challenge.cname-example.hosted.net (hosted here)"} {
		if how, err := m.Route(d); err != nil || how != want {
			t.Errorf("%s: %q %v", d, how, err)
		}
	}
	for _, d := range []string{"elsewhere.example", "sneaky.example"} {
		if _, err := m.Route(d); err == nil || !strings.Contains(err.Error(), "add a CNAME from _acme-challenge."+d) {
			t.Errorf("%s routed: %v", d, err)
		}
	}

	ctx := context.Background()
	err := m.PublishChallenges(ctx, map[string][]string{
		"_acme-challenge.example.com":      {"v1", "v2"}, // the name and its wildcard
		"_acme-challenge.shop.example.org": {"v3"},
		"_acme-challenge.hosted.net":       {"v4"},
		"_acme-challenge.cname.example":    {"v5"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := cf.values("_acme-challenge.example.com"); !slices.Equal(got, []string{`"v1"`, `"v2"`}) {
		t.Errorf("cloudflare: %v (the stale record must go)", got)
	}
	if got := r53.sets["_acme-challenge.shop.example.org."]; !slices.Equal(got, []string{`"v3"`}) {
		t.Errorf("route53: %v", r53.sets)
	}
	last := local.got[len(local.got)-1]
	if len(last) != 2 || last["_acme-challenge.hosted.net"][0] != "v4" || last["_acme-challenge.cname-example.hosted.net"][0] != "v5" {
		t.Errorf("local: %v", last)
	}
	if !slices.Contains(*waited, "example.com _acme-challenge.example.com") || !slices.Contains(*waited, "example.org _acme-challenge.shop.example.org") {
		t.Errorf("waited %v", *waited)
	}

	if err := m.PublishChallenges(ctx, map[string][]string{}); err != nil {
		t.Fatal(err)
	}
	if got := cf.values("_acme-challenge.example.com"); len(got) != 0 {
		t.Errorf("cloudflare left %v", got)
	}
	if len(r53.sets) != 0 || r53.seen[len(r53.seen)-1] != "DELETE" {
		t.Errorf("route53 left %v", r53.sets)
	}
	if last := local.got[len(local.got)-1]; len(last) != 0 {
		t.Errorf("local left %v", last)
	}
}

func TestUnroutableChallengePublishesNothing(t *testing.T) {
	m, cf, _, local, _ := rig(t)
	m.Add(AddSpec{Kind: KindCloudflare, Name: "CF", Token: cfToken})
	err := m.PublishChallenges(context.Background(), map[string][]string{"_acme-challenge.example.com": {"v1"}, "_acme-challenge.nowhere.example": {"v2"}})
	if err == nil {
		t.Fatal("published with a name nowhere")
	}
	if got := cf.values("_acme-challenge.example.com"); !slices.Equal(got, []string{`"stale"`}) {
		t.Errorf("published before checking every route: %v", got)
	}
	for _, g := range local.got {
		if len(g) > 0 {
			t.Errorf("local got %v", g)
		}
	}
}
