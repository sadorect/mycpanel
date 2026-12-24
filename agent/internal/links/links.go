// Package links decides which symbolic links from archives and imports may
// be created: only those that stay inside the folder being filled, however
// they are combined with other links.
package links

import (
	"path"
	"strings"
)

// Safe reports whether a link called name (relative to the destination
// folder) with the given target stays inside the folder, provided name's
// parent is a real folder and not itself reached through a link.
//
// ".." is only accepted at the start of the target. There it climbs from
// the link's real place, so counting is exact; after a name it would climb
// from wherever that name leads, which may be another link.
func Safe(name, target string) bool {
	if target == "" || strings.HasPrefix(target, "/") || strings.ContainsRune(target, 0) || strings.ContainsRune(name, 0) {
		return false
	}
	name = path.Clean("/" + name)[1:]
	if name == "" {
		return false
	}
	depth := strings.Count(name, "/")
	down := false
	for _, part := range strings.Split(target, "/") {
		switch part {
		case "", ".":
		case "..":
			if depth--; down || depth < 0 {
				return false
			}
		default:
			down = true
		}
	}
	return true
}

// Tree remembers the links made so far in one destination, for writers that
// cannot look at the destination itself (a stream to tar).
type Tree struct {
	links map[string]bool // the links
	dirs  map[string]bool // real folders that hold links
}

// Allow reports whether the link may be made, and remembers it.
func (t *Tree) Allow(name, target string) bool {
	name = path.Clean("/" + name)[1:]
	if !Safe(name, target) || t.dirs[name] {
		return false
	}
	var parents []string
	for p := path.Dir(name); p != "."; p = path.Dir(p) {
		if t.links[p] {
			return false
		}
		parents = append(parents, p)
	}
	if t.links == nil {
		t.links, t.dirs = map[string]bool{}, map[string]bool{}
	}
	t.links[name] = true
	for _, p := range parents {
		t.dirs[p] = true
	}
	return true
}
