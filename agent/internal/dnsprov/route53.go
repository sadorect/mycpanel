package dnsprov

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/sigv4"
)

// route53 speaks Route 53's REST API (2013-04-01), signed with SigV4.
type route53 struct {
	base, ak, sk string
	http         *http.Client
	now          func() time.Time
}

func (r *route53) do(ctx context.Context, method, path string, body []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, r.base+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/xml")
	}
	sigv4.Sign(req, r.ak, r.sk, "us-east-1", "route53", sigv4.SHA256Hex(body), r.now())
	resp, err := r.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error struct{ Code, Message string } `xml:"Error"`
		}
		xml.Unmarshal(b, &e)
		if e.Error.Message != "" {
			return fmt.Errorf("Route 53: %s (%s)", e.Error.Message, e.Error.Code)
		}
		return fmt.Errorf("Route 53 answered %s", resp.Status)
	}
	if out != nil {
		return xml.Unmarshal(b, out)
	}
	return nil
}

func (r *route53) check(ctx context.Context) error {
	return r.do(ctx, http.MethodGet, "/2013-04-01/hostedzone?maxitems=1", nil, nil)
}

type r53Zones struct {
	HostedZones []struct {
		ID     string `xml:"Id"`
		Name   string `xml:"Name"`
		Config struct {
			PrivateZone bool `xml:"PrivateZone"`
		} `xml:"Config"`
	} `xml:"HostedZones>HostedZone"`
}

func (r *route53) zone(ctx context.Context, name string) (string, string, error) {
	labels := strings.Split(name, ".")
	for i := 0; i < len(labels)-1; i++ {
		cand := strings.Join(labels[i:], ".")
		var z r53Zones
		if err := r.do(ctx, http.MethodGet, "/2013-04-01/hostedzonesbyname?maxitems=5&dnsname="+url.QueryEscape(cand), nil, &z); err != nil {
			return "", "", err
		}
		for _, hz := range z.HostedZones {
			if strings.EqualFold(strings.TrimSuffix(hz.Name, "."), cand) && !hz.Config.PrivateZone {
				return strings.TrimPrefix(hz.ID, "/hostedzone/"), cand, nil
			}
		}
	}
	return "", "", nil
}

type r53RRSet struct {
	Name   string   `xml:"Name"`
	Type   string   `xml:"Type"`
	TTL    int      `xml:"TTL"`
	Values []string `xml:"ResourceRecords>ResourceRecord>Value"`
}

func (r *route53) set(ctx context.Context, zoneID, _ string, name string, values []string) error {
	fqdn := name + "."
	// what is there now (DELETE needs the exact set)
	var cur struct {
		Sets []r53RRSet `xml:"ResourceRecordSets>ResourceRecordSet"`
	}
	zp := "/2013-04-01/hostedzone/" + url.PathEscape(zoneID) + "/rrset"
	if err := r.do(ctx, http.MethodGet, zp+"?maxitems=1&type=TXT&name="+url.QueryEscape(fqdn), nil, &cur); err != nil {
		return err
	}
	var existing *r53RRSet
	for i := range cur.Sets {
		if strings.EqualFold(cur.Sets[i].Name, fqdn) && cur.Sets[i].Type == "TXT" {
			existing = &cur.Sets[i]
		}
	}
	type change struct {
		Action string   `xml:"Action"`
		Set    r53RRSet `xml:"ResourceRecordSet"`
	}
	var changes []change
	if len(values) == 0 {
		if existing == nil {
			return nil
		}
		changes = append(changes, change{"DELETE", *existing})
	} else {
		set := r53RRSet{Name: fqdn, Type: "TXT", TTL: 60}
		for _, v := range values {
			set.Values = append(set.Values, `"`+v+`"`)
		}
		changes = append(changes, change{"UPSERT", set})
	}
	body := struct {
		XMLName xml.Name `xml:"https://route53.amazonaws.com/doc/2013-04-01/ ChangeResourceRecordSetsRequest"`
		Comment string   `xml:"ChangeBatch>Comment"`
		Changes []change `xml:"ChangeBatch>Changes>Change"`
	}{Comment: "ACME challenge (mycpanel)", Changes: changes}
	b, _ := xml.Marshal(body)
	return r.do(ctx, http.MethodPost, zp, append([]byte(xml.Header), b...), nil)
}
