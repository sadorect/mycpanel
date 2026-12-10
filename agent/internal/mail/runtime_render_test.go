package mail

import (
	"os"
	"path/filepath"
	"testing"
)

// TestRenderForRuntime writes the Dovecot drop-ins and one passwd line
// (info@shop.com, password s3cret-Password, quota 1 MB) to $RENDER_OUT, for
// checking a real Dovecot end to end (login, LMTP delivery, quota) on a
// scratch machine:
//
//	RENDER_OUT=/tmp/dv V=2.4 U=$(id -u) G=$(id -g) go test -run TestRenderForRuntime ./internal/mail
//
// then include the two files from a dovecot.conf and deliver with
// doveadm/lmtp. Skipped unless RENDER_OUT is set.
func TestRenderForRuntime(t *testing.T) {
	out := os.Getenv("RENDER_OUT")
	if out == "" {
		t.Skip()
	}
	m := &Manager{DovecotVersion: os.Getenv("V"), PasswdFile: filepath.Join(out, "passwd"), SnakeoilCert: filepath.Join(out, "cert.pem"), SnakeoilKey: filepath.Join(out, "key.pem")}
	a, b := m.renderDovecot(Setup{}, nil)
	os.WriteFile(filepath.Join(out, "05-mycpanel-auth.conf"), []byte(a), 0o644)
	os.WriteFile(filepath.Join(out, "99-mycpanel.conf"), []byte(b), 0o644)
	h := sha512Crypt("s3cret-Password", "abcdefgh", 5000)
	line := "info@shop.com:{SHA512-CRYPT}" + h + ":" + os.Getenv("U") + ":" + os.Getenv("G") + "::" + filepath.Join(out, "home/shop/mailboxes/shop.com/info") + "::" + quotaField(os.Getenv("V"), 1) + "\n"
	os.WriteFile(filepath.Join(out, "passwd"), []byte(line), 0o640)
}
