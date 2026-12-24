package links

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSafe(t *testing.T) {
	for _, c := range []struct {
		name, target string
		ok           bool
	}{
		{"a/l", "b", true}, {"a/l", "../x", true}, {"a/l", "../../x", false}, {"l", "../x", false},
		{"a/b/l", "../../c/./d", true}, {"a/l", "/etc", false}, {"a/l", "x/../../..", false},
		{"a/b/l", "x/../y", false}, // ".." after a name: that name may be a link
		{"l", "", false}, {"", "x", false}, {"l", "a\x00b", false}, {"./a//l", "../x", true}, {"./l", "../x", false},
		{"current", "releases/20261224", true}, {"releases/1/storage", "../../shared/storage", true},
	} {
		if Safe(c.name, c.target) != c.ok {
			t.Errorf("%+v", c)
		}
	}
}

func TestTreeRefusesLinksBelowLinks(t *testing.T) {
	var tr Tree
	if !tr.Allow("a/one", "b") || !tr.Allow("top", "a") {
		t.Fatal("ordinary links refused")
	}
	if tr.Allow("top/x", "../y") {
		t.Error("a link was accepted below another link")
	}
	if tr.Allow("a", "b") {
		t.Error("a folder holding links was replaced by a link")
	}
}

// Whatever set of links is accepted, following any of them on a real disk
// never leaves the folder.
func FuzzTreeStaysInside(f *testing.F) {
	f.Add("a/b\n..\nc\na/b\nc/d\n../..")
	f.Add("x/y/l\n../../z\nz\nx\nz/q\n..")
	f.Add("a\nb\nb\na\nd/e\n../a/b")
	f.Fuzz(func(t *testing.T, s string) {
		parts := strings.Split(s, "\n")
		if len(parts) > 24 || len(s) > 400 {
			t.Skip()
		}
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		// real folders around the destination, so an escape resolves
		dest := filepath.Join(root, "o1", "o2", "dest")
		if err := os.MkdirAll(dest, 0o755); err != nil {
			t.Fatal(err)
		}
		var tr Tree
		var made []string
		for i := 0; i+1 < len(parts); i += 2 {
			name, target := parts[i], parts[i+1]
			clean := filepath.Clean("/" + name)[1:]
			if clean == "" || !tr.Allow(name, target) {
				continue
			}
			p := filepath.Join(dest, clean)
			if os.MkdirAll(filepath.Dir(p), 0o755) != nil || os.Symlink(target, p) != nil {
				continue
			}
			made = append(made, p)
		}
		for _, p := range made {
			got, err := filepath.EvalSymlinks(p)
			if err != nil {
				continue // leads nowhere, or in a circle
			}
			if got != dest && !strings.HasPrefix(got, dest+"/") {
				t.Fatalf("%s leads to %s (from %q)", p, got, parts)
			}
		}
	})
}
