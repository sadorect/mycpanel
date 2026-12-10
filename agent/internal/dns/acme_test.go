package dns

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/certs"
	"github.com/sadorect/mycpanel/agent/internal/certs/acmetest"
	"github.com/sadorect/mycpanel/agent/internal/execx"
)

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// liveBIND runs a real named (unprivileged, on spare ports) over the rig's
// configuration, with rndc wired to it. Skipped when named is missing.
func liveBIND(t *testing.T, r *rig) string {
	t.Helper()
	needTool(t, "named")
	needTool(t, "rndc")
	dnsPort, ctlPort := freePort(t), freePort(t)
	secret := make([]byte, 32)
	rand.Read(secret)
	key := fmt.Sprintf("key \"t\" { algorithm hmac-sha256; secret %q; };\n", base64.StdEncoding.EncodeToString(secret))
	etc := filepath.Dir(r.m.MainConf)
	os.WriteFile(r.m.MainConf, []byte(key+fmt.Sprintf(`controls { inet 127.0.0.1 port %d allow { 127.0.0.1; } keys { "t"; }; };
options { directory "%[2]s"; listen-on port %[3]d { 127.0.0.1; }; listen-on-v6 { none; }; pid-file "%[2]s/named.pid";
	session-keyfile "%[2]s/session.key"; recursion no; dnssec-validation no; };
include "%[4]s/named.conf.local";
`, ctlPort, r.dir, dnsPort, etc)), 0o644)
	rndcConf := filepath.Join(r.dir, "rndc.conf")
	os.WriteFile(rndcConf, []byte(key+fmt.Sprintf("options { default-key \"t\"; default-server 127.0.0.1; default-port %d; };\n", ctlPort)), 0o644)
	r.m.Rndc = []string{"rndc", "-c", rndcConf}
	r.m.Run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		r.calls = append(r.calls, name+" "+strings.Join(args, " "))
		if name == "systemctl" {
			return []byte("active\n"), nil
		}
		return execx.Exec(ctx, name, args...)
	}
	cmd := exec.Command("named", "-g", "-c", r.m.MainConf)
	logf, _ := os.Create(filepath.Join(r.dir, "named.log"))
	cmd.Stdout, cmd.Stderr = logf, logf
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	for i := 0; ; i++ {
		if exec.Command("rndc", "-c", rndcConf, "status").Run() == nil {
			break
		}
		if i > 50 {
			b, _ := os.ReadFile(filepath.Join(r.dir, "named.log"))
			t.Fatalf("named did not start:\n%s", b)
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Sprintf("127.0.0.1:%d", dnsPort)
}

func TestWildcardCertificateOverDNS01WithRealBIND(t *testing.T) {
	needTool(t, "named-checkzone")
	r := newRig(t, "shop.example")
	local := liveBIND(t, r)
	r.m.WaitServed = func(ctx context.Context, zone, name string, values []string) error {
		return WaitTXT(ctx, []string{local}, name, values, 100*time.Millisecond)
	}
	r.settings(t, Settings{Nameservers: twoNS, IPv4: "203.0.113.5"})
	if _, err := r.m.Create(CreateSpec{Domain: "shop.example"}); err != nil {
		t.Fatal(err)
	}

	ca, _ := acmetest.New()
	srv := httptest.NewTLSServer(ca.Handler())
	defer srv.Close()
	ca.BaseURL, ca.DNSAddr, ca.HTTPAddr = srv.URL, local, "127.0.0.1:1"
	cm := &certs.Manager{DirectoryURL: srv.URL + "/dir", StateDir: filepath.Join(r.dir, "certs"), Webroot: filepath.Join(r.dir, "webroot"),
		HTTPClient: srv.Client(), Timeout: time.Minute}
	cm.EnsureDirs()
	info, err := cm.ObtainDNS(context.Background(), []string{"shop.example", "*.shop.example"}, r.m)
	if err != nil {
		b, _ := os.ReadFile(filepath.Join(r.dir, "named.log"))
		t.Fatalf("%v\nnamed log:\n%s", err, b)
	}
	if !certs.Covers(info.Names, "www.shop.example") {
		t.Errorf("names %v", info.Names)
	}
	// the challenge records are gone again, from the file and from BIND
	zone, _ := os.ReadFile(r.m.zoneFile("shop.example"))
	if strings.Contains(string(zone), "_acme-challenge") {
		t.Errorf("challenge left in the zone:\n%s", zone)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	res := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, local)
	}}
	if got, err := res.LookupTXT(ctx, "_acme-challenge.shop.example"); len(got) != 0 || err == nil {
		t.Errorf("BIND still serves a challenge: %v %v", got, err)
	}
	if got, err := res.LookupHost(ctx, "www.shop.example"); err != nil || len(got) != 1 {
		t.Errorf("the lookup itself must work: %v %v", got, err)
	}

	// names outside hosted zones are refused before anything changes
	if err := r.m.PublishChallenges(context.Background(), map[string][]string{"_acme-challenge.elsewhere.org": {"x"}}); err == nil || !strings.Contains(err.Error(), "not in a zone this server hosts") {
		t.Errorf("got %v", err)
	}
}

func TestWaitTXTNamesTheLaggingServer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	err := WaitTXT(ctx, []string{"127.0.0.1:1", "127.0.0.1:1"}, "_acme-challenge.shop.example", []string{"v"}, 50*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "not served yet by 127.0.0.1:1") || strings.Count(err.Error(), "127.0.0.1:1") != 1 {
		t.Errorf("got %v", err)
	}
}

func TestDelegationNote(t *testing.T) {
	r := newRig(t, "shop.example")
	needTool(t, "named-checkconf")
	r.settings(t, Settings{Nameservers: twoNS})
	old := LookupNS
	defer func() { LookupNS = old }()
	for _, c := range []struct {
		ns   []string
		err  error
		want string
	}{
		{[]string{"ns2.host.example.net."}, nil, ""},
		{[]string{"ns1.registrar.example."}, nil, "delegated to ns1.registrar.example, not to"},
		{nil, fmt.Errorf("NXDOMAIN"), "could not look up"},
	} {
		LookupNS = func(context.Context, string) ([]string, error) { return c.ns, c.err }
		got := r.m.DelegationNote("shop.example")
		if c.want == "" && got != "" || c.want != "" && !strings.Contains(got, c.want) {
			t.Errorf("%v: %q", c.ns, got)
		}
	}
}
