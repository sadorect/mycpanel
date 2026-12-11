package mail

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sadorect/mycpanel/agent/internal/domains"
	"github.com/sadorect/mycpanel/agent/internal/mutate"
)

// Sending limits: rspamd counts the recipients each hosting account sends
// to per hour (in Redis) and defers mail beyond its limit (4xx: clients
// and Postfix's pickup try again later). An account is known by the
// mailbox that logged in (its domain's account) or, for mail sent on this
// server (PHP's mail(), sendmail), by the user id Postfix's pickup records
// in the first Received header; only mail without a client address is
// read that way. Counting is per user id, so new accounts get the default
// limit without a rewrite.
type Limits struct {
	// DefaultPerHour applies to every account without its own limit; 0 = none.
	DefaultPerHour int `json:"default_per_hour"`
	// Accounts: recipients per hour; 0 = the account may not send at all.
	Accounts map[string]int `json:"accounts,omitempty"`
}

type LimitsSpec struct {
	DefaultPerHour int            `json:"default_per_hour"`
	Accounts       map[string]int `json:"accounts"`
	DryRun         bool           `json:"dry_run"`
}

// AccountSending is one account's limit and what it sent this hour.
type AccountSending struct {
	User     string `json:"user"`
	Limit    int    `json:"limit"` // -1: no limit, 0: may not send
	Own      bool   `json:"own"`   // its own limit, not the default
	SentHour int64  `json:"sent"`  // recipients this hour (-1: unknown)
}

const (
	maxPerHour  = 100000
	limitScript = "rspamd.local.lua"
	limitKey    = "mycpanel:sent:"
)

func (m *Manager) limitScriptPath() string { return filepath.Join(m.RspamdDir, limitScript) }

// limitFiles: the limits need no file in local.d (the script holds them).
func (m *Manager) limitFiles(s Setup) map[string]string { return nil }

func (m *Manager) minUID() int {
	if m.MinUID > 0 {
		return m.MinUID
	}
	return 1000
}

// renderLimits is the rspamd Lua rule with the accounts' user ids.
func (m *Manager) renderLimits(s Setup, ds []Domain) string {
	uid := func(user string) (int, bool) {
		if m.UID == nil {
			return 0, false
		}
		n, _, err := m.UID(user)
		return n, err == nil
	}
	var doms, lims []string
	for _, d := range ds {
		if n, ok := uid(d.User); ok {
			doms = append(doms, fmt.Sprintf("  [%q] = %d,", d.Domain, n))
		}
	}
	for _, user := range sortedUsers(s.Limits.Accounts) {
		if n, ok := uid(user); ok {
			lims = append(lims, fmt.Sprintf("  [%d] = %d, -- %s", n, s.Limits.Accounts[user], user))
		}
	}
	return "-- " + marker + " (do not edit: changes are overwritten)\n" +
		"-- Sending limits per hosting account (recipients per hour), counted in Redis.\n" +
		"local domains = {\n" + strings.Join(doms, "\n") + "\n}\n" +
		"local limits = {\n" + strings.Join(lims, "\n") + "\n}\n" +
		"local default_limit = " + strconv.Itoa(s.Limits.DefaultPerHour) + "\n" +
		"local min_uid = " + strconv.Itoa(m.minUID()) + "\n" +
		limitsLua
}

const limitsLua = `
local rspamd_logger = require "rspamd_logger"
local lua_redis = require "lua_redis"
local N = 'mycpanel_limits'
local redis_params = lua_redis.parse_redis_server(N)

-- the sending account's user id and how it was recognized
local function sender(task)
  local user = task:get_user()
  if user then
    local d = string.match(string.lower(user), '@([^@]+)$')
    if d and domains[d] then
      return domains[d], 'mailbox ' .. user
    end
    return nil
  end
  local ip = task:get_from_ip()
  if ip and ip:is_valid() then
    return nil
  end
  -- mail sent on this server: Postfix's pickup notes the sender's user id
  local rh = task:get_header_full('Received')
  if rh and rh[1] then
    local uid = tonumber(string.match(rh[1].value or '', 'from userid (%d+)'))
    if uid and uid >= min_uid then
      return uid, 'user id ' .. uid
    end
  end
  return nil
end

if redis_params then
  rspamd_config:register_symbol({
    name = 'MYCPANEL_SEND_LIMIT',
    type = 'prefilter',
    priority = 5,
    flags = 'empty,nostat',
    callback = function(task)
      local uid, who = sender(task)
      if not uid then
        return
      end
      local limit = limits[uid]
      if limit == nil then
        limit = default_limit
        if limit == 0 then
          return
        end
      end
      if limit == 0 then
        task:set_pre_result('reject', 'sending mail is suspended for this account', N)
        return
      end
      local rcpts = task:get_recipients('smtp') or {}
      local n = math.max(#rcpts, 1)
      local key = 'mycpanel:sent:' .. uid .. ':' .. os.date('!%Y%m%d%H')
      local function counted(err, data)
        if err then
          rspamd_logger.errx(task, 'sending limit: redis: %s', err)
          return
        end
        local total = tonumber(data) or 0
        if total > limit then
          rspamd_logger.infox(task, 'sending limit of %s reached by %s (%s recipients this hour)', limit, who, total)
          task:set_pre_result('soft reject', string.format('sending limit reached: %d recipients an hour', limit), N)
        end
      end
      lua_redis.redis_make_request(task, redis_params, key, true, counted, 'INCRBY', {key, tostring(n)})
      lua_redis.redis_make_request(task, redis_params, key, true, function() end, 'EXPIRE', {key, '7200'})
    end,
  })
else
  rspamd_logger.errx(rspamd_config, 'mycpanel sending limits: no redis servers configured')
end
`

func sortedUsers(m map[string]int) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// limitScriptStep writes the limits script when it changed (spam
// filtering on).
func (m *Manager) limitScriptStep(s Setup, ds []Domain) (mutate.Step, bool) {
	if m.RspamdDir == "" || !s.Enabled || !s.Spam.Enabled {
		return mutate.Step{}, false
	}
	p := m.limitScriptPath()
	return fileStep("write rspamd's sending limits "+p, p, m.renderLimits(s, ds), 0o644, nil)
}

// limitScriptRemove takes our script away (spam filtering off).
func (m *Manager) limitScriptRemove() (mutate.Step, bool) {
	if m.RspamdDir == "" {
		return mutate.Step{}, false
	}
	p := m.limitScriptPath()
	old, err := os.ReadFile(p)
	if err != nil || !strings.Contains(firstLine(string(old)), marker) {
		return mutate.Step{}, false
	}
	return mutate.Step{Desc: "remove " + p, Do: func() error { return removeIfExists(p) }, Undo: func() error { return writeAtomic(p, old, 0o644) }}, true
}

// limitScriptConflict refuses a rspamd.local.lua that is not ours.
func (m *Manager) limitScriptConflict() error {
	if m.RspamdDir == "" {
		return nil
	}
	b, err := os.ReadFile(m.limitScriptPath())
	if err == nil && !strings.Contains(firstLine(string(b)), marker) {
		return domains.Conflict(m.limitScriptPath() + " exists and was not written by mycpanel; refusing to overwrite it (move its rules into local.d)")
	}
	return nil
}

// SetLimits changes the sending limits (spam filtering must be on: rspamd
// enforces them).
func (m *Manager) SetLimits(spec LimitsSpec) (*Result, error) {
	if spec.DefaultPerHour < 0 || spec.DefaultPerHour > maxPerHour {
		return nil, domains.Invalid(fmt.Sprintf("the default limit is 0 (none) to %d recipients an hour", maxPerHour))
	}
	sites, err := m.Sites()
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	for _, r := range sites {
		known[r.User] = true
	}
	accounts := map[string]int{}
	for user, n := range spec.Accounts {
		if !known[user] {
			return nil, domains.Invalid(user + " is not a hosting account")
		}
		if n < 0 || n > maxPerHour {
			return nil, domains.Invalid(fmt.Sprintf("%s: a limit is 0 (no sending) to %d recipients an hour", user, maxPerHour))
		}
		accounts[user] = n
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	old, err := m.loadSetup()
	if err != nil {
		return nil, err
	}
	if !old.Enabled || !old.Spam.Enabled {
		return nil, domains.Invalid("sending limits are enforced by rspamd: turn on spam filtering first")
	}
	if err := m.limitScriptConflict(); err != nil {
		return nil, err
	}
	ns := old
	ns.Limits = Limits{DefaultPerHour: spec.DefaultPerHour, Accounts: accounts}
	if len(accounts) == 0 {
		ns.Limits.Accounts = nil
	}
	res := &Result{Status: "planned"}
	if fmt.Sprint(old.Limits) == fmt.Sprint(ns.Limits) {
		res.Status, res.Steps = "unchanged", []string{}
		return res, nil
	}
	ds, err := m.Domains()
	if err != nil {
		return nil, err
	}
	var steps []mutate.Step
	if st, ok := m.limitScriptStep(ns, ds); ok {
		steps = append(steps, st, m.test("check rspamd's configuration (rspamadm configtest)", m.RspamdTest, "rspamd"),
			mutate.Step{Desc: "reload rspamd", Do: func() error { return m.reloadIfActive(rspamdService) }})
	}
	steps = append(steps, mutate.Step{Desc: "record the sending limits", Do: func() error { return writeJSON(m.setupPath(), ns) }, Undo: func() error { return writeJSON(m.setupPath(), old) }})
	return m.finish(res, steps, spec.DryRun, "updated")
}

// Sending lists every hosting account's limit and recipients this hour.
func (m *Manager) Sending() ([]AccountSending, error) {
	s := m.setup()
	sites, err := m.Sites()
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var users []string
	for _, r := range sites {
		if !seen[r.User] {
			seen[r.User] = true
			users = append(users, r.User)
		}
	}
	sort.Strings(users)
	out := []AccountSending{}
	var keys []string
	hour := m.now().UTC().Format("2006010215")
	for _, u := range users {
		a := AccountSending{User: u, Limit: s.Limits.DefaultPerHour, SentHour: -1}
		if a.Limit == 0 {
			a.Limit = -1
		}
		if n, ok := s.Limits.Accounts[u]; ok {
			a.Limit, a.Own = n, true
		}
		key := ""
		if m.UID != nil {
			if uid, _, err := m.UID(u); err == nil {
				key = limitKey + strconv.Itoa(uid) + ":" + hour
			}
		}
		keys = append(keys, key)
		out = append(out, a)
	}
	if s.Enabled && s.Spam.Enabled && len(keys) > 0 {
		if vals, err := m.redisMGet(keys); err == nil {
			for i, v := range vals {
				if i < len(keys) && keys[i] != "" {
					out[i].SentHour = v
				}
			}
		}
	}
	return out, nil
}

// redisMGet reads integer counters (missing: 0) with one MGET.
func (m *Manager) redisMGet(keys []string) ([]int64, error) {
	c, err := net.DialTimeout("tcp", m.redisAddr(), 3*time.Second)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	var b strings.Builder
	fmt.Fprintf(&b, "*%d\r\n$4\r\nMGET\r\n", len(keys)+1)
	for _, k := range keys {
		if k == "" {
			k = limitKey + "none"
		}
		fmt.Fprintf(&b, "$%d\r\n%s\r\n", len(k), k)
	}
	if _, err := io.WriteString(c, b.String()); err != nil {
		return nil, err
	}
	r := bufio.NewReader(c)
	line, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(line, "*") {
		return nil, fmt.Errorf("redis: %s", strings.TrimSpace(line))
	}
	n, _ := strconv.Atoi(strings.TrimSpace(line[1:]))
	out := make([]int64, n)
	for i := 0; i < n; i++ {
		h, err := r.ReadString('\n')
		if err != nil || len(h) < 2 || h[0] != '$' {
			return nil, fmt.Errorf("redis: unexpected reply %q", h)
		}
		size, _ := strconv.Atoi(strings.TrimSpace(h[1:]))
		if size < 0 {
			continue
		}
		buf := make([]byte, size+2)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		out[i], _ = strconv.ParseInt(string(buf[:size]), 10, 64)
	}
	return out, nil
}
