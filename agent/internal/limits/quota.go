package limits

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/execx"
)

// Quota sets and reads user block quotas on the filesystem holding the
// homes, with the standard quota tools (setquota, repquota).
type Quota struct {
	Mount string
	Run   execx.Runner
}

// MountOf returns the mount point holding path, from a mountinfo file.
func MountOf(mountinfo, path string) (string, error) {
	f, err := os.Open(mountinfo)
	if err != nil {
		return "", err
	}
	defer f.Close()
	best := ""
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 5 {
			continue
		}
		mp := unescape(fields[4])
		if (path == mp || strings.HasPrefix(path, strings.TrimSuffix(mp, "/")+"/")) && len(mp) > len(best) {
			best = mp
		}
	}
	if best == "" {
		return "", fmt.Errorf("no mount point found for %s", path)
	}
	return best, sc.Err()
}

func unescape(s string) string {
	r := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	return r.Replace(s)
}

// DetectQuota returns a Quota when user quotas are on for the filesystem
// holding home; otherwise nil and why (shown to admins with the fix).
func DetectQuota(run execx.Runner, mountinfo, home string) (*Quota, string) {
	mount, err := MountOf(mountinfo, home)
	if err != nil {
		return nil, err.Error()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := run(ctx, "quotaon", "-p", "-u", mount)
	if strings.Contains(string(out), " is on") {
		return &Quota{Mount: mount, Run: run}, ""
	}
	if err != nil && len(out) == 0 {
		return nil, "the quota tools are not installed (apt install quota); disk limits are not enforced, usage is measured by scanning"
	}
	return nil, "user quotas are off on " + mount + ": add usrquota to its mount options, then run quotacheck -cum " + mount + " and quotaon -u " + mount + "; until then disk limits are not enforced and usage is measured by scanning"
}

// Set limits user to hardMB (0 = no limit); the soft limit is 95% of it,
// so the owner is warned (over-quota grace) before writes fail.
func (q *Quota) Set(user string, hardMB int) error {
	hard := int64(hardMB) * 1024
	soft := hard * 95 / 100
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := q.Run(ctx, "setquota", "-u", user, strconv.FormatInt(soft, 10), strconv.FormatInt(hard, 10), "0", "0", q.Mount)
	if err != nil {
		return fmt.Errorf("setquota %s: %v %s", user, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// DiskUse is one account's use from the quota system.
type DiskUse struct {
	Bytes, Files int64
	HardMB       int
}

// Report reads every user's use with one repquota call.
func (q *Quota) Report() (map[string]DiskUse, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	out, err := q.Run(ctx, "repquota", "-u", "-p", q.Mount)
	if err != nil {
		return nil, fmt.Errorf("repquota: %v", err)
	}
	return ParseRepquota(string(out)), nil
}

// ParseRepquota reads `repquota -u -p` output: per user, flags (two of
// - or +), block used/soft/hard (KiB), grace (seconds with -p), then the
// same for files.
//
//	shop      --  204800  972800 1024000      0     312      0      0      0
func ParseRepquota(out string) map[string]DiskUse {
	res := map[string]DiskUse{}
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if len(f) != 10 || len(f[1]) != 2 || strings.Trim(f[1], "+-") != "" {
			continue
		}
		used, err1 := strconv.ParseInt(f[2], 10, 64)
		hard, err2 := strconv.ParseInt(f[4], 10, 64)
		files, err3 := strconv.ParseInt(f[6], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			continue
		}
		res[strings.TrimPrefix(f[0], "#")] = DiskUse{Bytes: used * 1024, Files: files, HardMB: int(hard / 1024)}
	}
	return res
}
