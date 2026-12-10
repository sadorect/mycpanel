package mail

import (
	"os/exec"
	"strings"
	"testing"
)

func TestSHA512CryptKnownVectors(t *testing.T) {
	// from Drepper's specification
	for _, v := range []struct {
		pw, salt string
		rounds   int
		want     string
	}{
		{"Hello world!", "saltstring", 5000, "$6$saltstring$svn8UoSVapNtMuq1ukKS4tPQd8iKwSMHWjl/O817G3uBnIFNjnQJuesI68u4OTLiBFdcbYEdFCoEOfaS35inz1"},
		{"Hello world!", "saltstringsaltstring", 10000, "$6$rounds=10000$saltstringsaltst$OW1/O6BYHV6BcXZu8QVeXbDWra3Oeqh0sbHbbMCVNSnCM/UrjmM0Dp8vOuZeHBy/YTBmSK6H9qs/y3RnOaw5v."},
		{"This is just a test", "toolongsaltstring", 5000, "$6$toolongsaltstrin$lQ8jolhgVRVhY4b5pZKaysCLi0QBxGoNeKQzQ3glMhwllF7oGDZxUhx1yxdYcz/e1JSbq3y6JMxxl8audkUEm0"},
	} {
		if got := sha512Crypt(v.pw, v.salt, v.rounds); got != v.want {
			t.Errorf("%q/%q:\n got %s\nwant %s", v.pw, v.salt, got, v.want)
		}
	}
}

func TestSHA512CryptMatchesOpenSSL(t *testing.T) {
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("no openssl")
	}
	for _, pw := range []string{"x", "correct horse battery staple", strings.Repeat("long-password!", 10), "üñíçødé"} {
		out, err := exec.Command("openssl", "passwd", "-6", "-salt", "abcdefgh12345678", pw).Output()
		if err != nil {
			t.Fatal(err)
		}
		if got := sha512Crypt(pw, "abcdefgh12345678", 5000); got != strings.TrimSpace(string(out)) {
			t.Errorf("%q: %s vs openssl %s", pw, got, out)
		}
	}
	h, _ := HashPassword("secret")
	if !strings.HasPrefix(h, "$6$rounds=100000$") || len(h) != len("$6$rounds=100000$")+16+1+86 {
		t.Error(h)
	}
}
