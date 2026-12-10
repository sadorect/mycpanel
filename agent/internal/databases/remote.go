package databases

import (
	"fmt"
	"net"
	"sort"
	"strings"

	"github.com/sadorect/mycpanel/agent/internal/domains"
)

const maxRemoteHosts = 10

// NormalizeHosts validates a remote-access allowlist: single IPv4/IPv6
// addresses or IPv4 networks of /8 or narrower. "Anywhere" is refused on
// purpose: a database open to the internet is a breach waiting to happen.
func NormalizeHosts(hosts []string) ([]string, error) {
	seen := map[string]bool{}
	out := []string{}
	for _, h := range hosts {
		h = strings.TrimSpace(h)
		if h == "" {
			continue
		}
		var norm string
		if strings.Contains(h, "/") {
			ip, n, err := net.ParseCIDR(h)
			if err != nil || ip.To4() == nil {
				return nil, domains.Invalid(fmt.Sprintf("%q is not an IPv4 network like 203.0.113.0/24 (IPv6: list single addresses)", h))
			}
			ones, _ := n.Mask.Size()
			if ones < 8 {
				return nil, domains.Invalid(fmt.Sprintf("%s is too wide; allow specific addresses or networks of /8 or narrower", h))
			}
			norm = n.String()
			if ones == 32 {
				norm = n.IP.String()
			}
		} else {
			ip := net.ParseIP(h)
			if ip == nil {
				return nil, domains.Invalid(fmt.Sprintf("%q is not an IP address (host names are not accepted: they depend on DNS)", h))
			}
			if ip.IsUnspecified() {
				return nil, domains.Invalid(h + " means every address; list specific ones")
			}
			norm = ip.String()
		}
		if !seen[norm] {
			seen[norm] = true
			out = append(out, norm)
		}
	}
	if len(out) > maxRemoteHosts {
		return nil, domains.Invalid(fmt.Sprintf("at most %d remote addresses per login", maxRemoteHosts))
	}
	sort.Strings(out)
	return out, nil
}

// mysqlHost is the Host part for an allowlist entry. IPv4 networks use the
// ip/netmask form, which both MySQL and MariaDB understand.
func mysqlHost(h string) string {
	if ip, n, err := net.ParseCIDR(h); err == nil {
		return ip.Mask(n.Mask).String() + "/" + net.IP(n.Mask).String()
	}
	return h
}

// pgCIDR is the address column of a pg_hba line.
func pgCIDR(h string) string {
	if strings.Contains(h, "/") {
		return h
	}
	if net.ParseIP(h).To4() != nil {
		return h + "/32"
	}
	return h + "/128"
}

// HBARule lets login reach db from cidr with a SCRAM password.
type HBARule struct{ DB, Login, CIDR string }
