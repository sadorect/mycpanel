package firewall

import (
	"os"
	"path/filepath"
	"testing"
)

// TestWriteLiveFiles writes the jail and filter to F2B_OUT for checking with
// the real fail2ban (see docs: tested with fail2ban-client -t, fail2ban-regex).
func TestWriteLiveFiles(t *testing.T) {
	out := os.Getenv("F2B_OUT")
	if out == "" {
		t.Skip("F2B_OUT not set")
	}
	f := &Fail2ban{PanelLog: filepath.Join(out, "auth-failures.log"), PanelPorts: "http,https", SSHPorts: func() []int { return []int{22, 2222} }, MailOn: func() bool { return true }}
	os.WriteFile(filepath.Join(out, "conf", "jail.d", "mycpanel.conf"), []byte(f.RenderJails(F2BSettings{Enabled: true, MaxRetry: 5, FindMin: 10, BanMin: 60, Escalating: true, IgnoreIPs: []string{"198.51.100.0/24"}})), 0o644)
	os.WriteFile(filepath.Join(out, "conf", "filter.d", "mycpanel-panel.conf"), []byte(PanelFilter), 0o644)
}
