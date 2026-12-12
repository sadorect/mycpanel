package server

import (
	"os"
	"strings"
	"testing"

	"github.com/sadorect/mycpanel/agent/internal/deploy"
)

func TestDeployRoutes(t *testing.T) {
	me := os.Getuid()
	s, audit := domainServer(t, nil)
	start := `{"domain":"shop.test","id":"1","repo":"git@github.com:me/shop.git","branch":"main","script":"echo SECRET_TOKEN=abc"}`
	if code, _ := post(t, s, "/v1/deploy/start", "application/json", start, me); code != 503 {
		t.Fatalf("off: %d", code)
	}
	s.Deploy = &deploy.Manager{Sites: s.Domains, StateDir: t.TempDir()}
	if code, b := post(t, s, "/v1/deploy/start", "application/json", strings.Replace(start, `"main"`, `"-x"`, 1), me); code != 400 {
		t.Fatalf("bad branch: %d %v", code, b)
	}
	if code, b := post(t, s, "/v1/deploy/start", "application/json", strings.Replace(start, `git@github.com:me/shop.git`, `ext::sh -c id`, 1), me); code != 400 {
		t.Fatalf("bad repo: %d %v", code, b)
	}
	if code, _ := post(t, s, "/v1/deploy/start", "application/json", start, me); code != 404 {
		t.Fatalf("unknown site: %d", code)
	}
	if code, _, _ := call(t, s, "/v1/deploy/status?domain=shop.test&id=x"); code != 400 {
		t.Fatalf("bad id: %d", code)
	}
	if code, _ := post(t, s, "/v1/deploy/activate", "application/json", `{"domain":"shop.test","release":"../../etc"}`, me); code != 400 {
		t.Fatalf("bad release: %d", code)
	}
	// the build commands may hold secrets: never in the audit log
	if strings.Contains(audit.String(), "SECRET_TOKEN") || !strings.Contains(audit.String(), `"op":"deploy.start"`) {
		t.Fatalf("audit log: %s", audit.String())
	}
}
