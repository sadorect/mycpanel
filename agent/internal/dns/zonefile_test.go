package dns

import (
	"strings"
	"testing"
)

// a zone as Virtualmin (BIND) writes it
const virtualminZone = `$ttl 38400
example.com.	IN	SOA	vm.old-host.net. root.vm.old-host.net. (
			1702000000
			10800
			3600
			604800
			38400 )
example.com.	IN	NS	vm.old-host.net.
example.com.	IN	A	192.0.2.10
www.example.com.	IN	A	192.0.2.10
ftp	IN	CNAME	example.com.
mail.example.com.	IN	A	192.0.2.10
example.com.	IN	MX	5 mail.example.com.
example.com.	IN	TXT	"v=spf1 a mx a:example.com ip4:192.0.2.10 ?all"
202301._domainkey.example.com.	IN	TXT	( "v=DKIM1; k=rsa; "
	"p=MIGfMA0GCSqGSIb3DQEBAQUAA4GNADCBiQKBgQC" )
_dmarc.example.com.	IN	TXT	"v=DMARC1; p=none" ; policy
_sip._tcp	3600	IN	SRV	10 20 5060 sip.example.com.
@	IN	CAA	0 issue "letsencrypt.org"
shop	IN	AAAA	2001:db8::10
	IN	TXT	"same owner as the line above"
dev	IN	NS	ns1.elsewhere.org.
old	IN	HINFO	"PC" "Linux"
other.org.	IN	A	192.0.2.99
`

func TestParseZoneReadsAVirtualminZone(t *testing.T) {
	recs, skipped, err := ParseZone(virtualminZone, "example.com")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Record{}
	for _, r := range recs {
		got[r.Name+" "+r.Type] = r
	}
	for key, want := range map[string]string{
		"@ A": "192.0.2.10", "www A": "192.0.2.10", "ftp CNAME": "example.com", "@ MX": "mail.example.com",
		"202301._domainkey TXT": "v=DKIM1; k=rsa; p=MIGfMA0GCSqGSIb3DQEBAQUAA4GNADCBiQKBgQC", "_dmarc TXT": "v=DMARC1; p=none",
		"_sip._tcp SRV": "sip.example.com", "@ CAA": "letsencrypt.org", "shop AAAA": "2001:db8::10", "shop TXT": "same owner as the line above",
		"dev NS": "ns1.elsewhere.org",
	} {
		if got[key].Value != want {
			t.Errorf("%s = %q, want %q", key, got[key].Value, want)
		}
	}
	if got["@ MX"].Priority != 5 || got["_sip._tcp SRV"].Port != 5060 || got["_sip._tcp SRV"].TTL != 3600 || got["@ CAA"].Tag != "issue" {
		t.Errorf("fields: %+v %+v", got["@ MX"], got["_sip._tcp SRV"])
	}
	if _, ok := got["@ NS"]; ok {
		t.Error("the zone's own NS records come from the settings")
	}
	if got["@ A"].TTL != 0 {
		t.Error("the old zone's default TTL is not kept on each record")
	}
	s := strings.Join(skipped, "\n")
	if len(skipped) != 2 || !strings.Contains(s, "HINFO") || !strings.Contains(s, "outside the zone") {
		t.Errorf("skipped:\n%s", s)
	}
	if _, err := NormalizeAll(recs, "example.com", nil); err != nil {
		t.Errorf("the records are not accepted as a set: %v", err)
	}
}

func TestParseTTL(t *testing.T) {
	for in, want := range map[string]int{"3600": 3600, "1h": 3600, "1h30m": 5400, "2d": 172800, "1w": 604800} {
		if got, ok := parseTTL(in); !ok || got != want {
			t.Errorf("%s = %d", in, got)
		}
	}
	for _, in := range []string{"IN", "A", "h1", ""} {
		if _, ok := parseTTL(in); ok {
			t.Errorf("%q read as a TTL", in)
		}
	}
}
