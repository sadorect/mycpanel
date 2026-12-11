package mail

import (
	"bytes"
	"strconv"
	"text/template"
)

const marker = "managed-by: mycpanel"

// mainParams are the Postfix main.cf settings mail setup manages; their
// previous values are recorded and restored when mail is turned off.
func (m *Manager) mainParams(s Setup, cert, key string) [][2]string {
	ps := [][2]string{
		{"myhostname", s.Hostname},
		// mail sent on this server without a From comes from ACCOUNT@HOSTNAME (signed with the host key)
		{"myorigin", "$myhostname"},
		{"smtpd_tls_cert_file", cert},
		{"smtpd_tls_key_file", key},
		{"tls_server_sni_maps", m.sniMap()},
		{"smtpd_tls_security_level", "may"},
		{"smtp_tls_security_level", "may"},
		{"smtpd_tls_auth_only", "yes"},
		{"virtual_mailbox_domains", "texthash:" + m.mapPath("domains")},
		{"virtual_mailbox_maps", "texthash:" + m.mapPath("mailboxes")},
		{"virtual_alias_maps", "texthash:" + m.mapPath("aliases")},
		{"virtual_transport", "lmtp:unix:private/dovecot-lmtp"},
		{"smtpd_sender_login_maps", "texthash:" + m.mapPath("senders")},
		{"smtpd_milters", m.milters(s)},
		{"non_smtpd_milters", "$smtpd_milters"},
		{"milter_default_action", "accept"},
		{"message_size_limit", strconv.Itoa(s.SizeLimitMB * 1024 * 1024)},
		{"recipient_delimiter", "+"},
		{"disable_vrfy_command", "yes"},
	}
	if s.SRS && m.SRSMap != "" {
		ps = append(ps, m.srsParams()...)
	}
	return ps
}

// masterServices are the authenticated submission ports (587 with
// STARTTLS, 465 with implicit TLS): logins from Dovecot, a mailbox may only
// send as its own addresses, everything is DKIM-signed.
var masterServices = []struct {
	Name, Entry string
	Params      []string
}{
	{"submission/inet", "submission inet n - y - - smtpd", []string{"syslog_name=postfix/submission", "smtpd_tls_security_level=encrypt"}},
	{"submissions/inet", "submissions inet n - y - - smtpd", []string{"syslog_name=postfix/submissions", "smtpd_tls_wrappermode=yes"}},
}

var submissionParams = []string{
	"smtpd_sasl_auth_enable=yes",
	"smtpd_sasl_type=dovecot",
	"smtpd_sasl_path=private/auth",
	"smtpd_tls_auth_only=yes",
	"smtpd_client_restrictions=permit_sasl_authenticated,reject",
	"smtpd_sender_restrictions=reject_sender_login_mismatch",
	"smtpd_relay_restrictions=permit_sasl_authenticated,reject",
	"milter_macro_daemon_name=ORIGINATING",
}

const dkimPort = 8891

type dovecotData struct {
	Passwd, Cert, Key string
	SNI               []sniEntry // certificates per host name (the first is the default)
	// SieveBefore: Sieve is on, with this script run before each mailbox's own.
	SieveBefore string
}

// Authentication comes first (05-): Dovecot asks passdbs in order, so
// mailbox logins never wait for PAM, and an address with a wrong password
// stops here instead of going on to system accounts.
var dovecotAuth = map[string]*template.Template{
	"2.3": template.Must(template.New("a23").Parse(`# ` + marker + ` (do not edit: changes are overwritten)
# Mailboxes of the panel's mail domains: full addresses as login names.
passdb {
  driver = passwd-file
  args = scheme=SHA512-CRYPT username_format=%u {{.Passwd}}
  username_filter = *@*
  result_failure = return-fail
}
userdb {
  driver = passwd-file
  args = username_format=%u {{.Passwd}}
  override_fields = mail=maildir:~/Maildir
}
`)),
	"2.4": template.Must(template.New("a24").Parse(`# ` + marker + ` (do not edit: changes are overwritten)
# Mailboxes of the panel's mail domains: full addresses as login names.
passdb mycpanel {
  driver = passwd-file
  passwd_file_path = {{.Passwd}}
  default_password_scheme = SHA512-CRYPT
  username_filter = *@*
  result_failure = return-fail
}
userdb mycpanel {
  driver = passwd-file
  passwd_file_path = {{.Passwd}}
  fields {
    mail_driver = maildir
    mail_path = ~/Maildir
    mail_inbox_path = ~/Maildir
  }
}
`)),
}

// Everything else comes last (99-) so it wins over the distribution's files.
var dovecotMain = map[string]*template.Template{
	"2.3": template.Must(template.New("m23").Parse(`# ` + marker + ` (do not edit: changes are overwritten)
# Delivery from Postfix (LMTP), logins for Postfix's submission ports,
# per-mailbox quotas, TLS with the mail host name's certificate.
mail_plugins = $mail_plugins quota
protocol imap {
  mail_plugins = $mail_plugins imap_quota
}
plugin {
  quota = maildir:User quota
  quota_exceeded_message = The mailbox is full.
}
service lmtp {
  unix_listener /var/spool/postfix/private/dovecot-lmtp {
    mode = 0600
    user = postfix
    group = postfix
  }
}
service auth {
  unix_listener /var/spool/postfix/private/auth {
    mode = 0660
    user = postfix
    group = postfix
  }
}
ssl = required
ssl_cert = <{{.Cert}}
ssl_key = <{{.Key}}
ssl_min_protocol = TLSv1.2
{{- range .SNI}}
local_name {{.Host}} {
  ssl_cert = <{{.Chain}}
  ssl_key = <{{.Key}}
}
{{- end}}
auth_mechanisms = plain login
recipient_delimiter = +
namespace inbox {
  mailbox Drafts {
    auto = subscribe
  }
  mailbox Junk {
    auto = subscribe
  }
  mailbox Trash {
    auto = subscribe
  }
  mailbox Sent {
    auto = subscribe
  }
}
{{- if .SieveBefore}}
# Sieve on delivery: the panel's script (spam into Junk), then the
# mailbox's own (filters and vacation replies the panel writes).
protocol lmtp {
  mail_plugins = $mail_plugins sieve
}
plugin {
  sieve = file:~/.dovecot.sieve
  sieve_before = {{.SieveBefore}}
  sieve_max_redirects = 4
  sieve_vacation_min_period = 1d
}
{{- end}}
`)),
	"2.4": template.Must(template.New("m24").Parse(`# ` + marker + ` (do not edit: changes are overwritten)
# Delivery from Postfix (LMTP), logins for Postfix's submission ports,
# per-mailbox quotas, TLS with the mail host name's certificate.
mail_plugins {
  quota = yes
}
protocol imap {
  mail_plugins {
    imap_quota = yes
  }
}
quota "User quota" {
  driver = count
}
quota_exceeded_message = The mailbox is full.
service lmtp {
  unix_listener /var/spool/postfix/private/dovecot-lmtp {
    mode = 0600
    user = postfix
    group = postfix
  }
}
service auth {
  unix_listener /var/spool/postfix/private/auth {
    mode = 0660
    user = postfix
    group = postfix
  }
}
ssl = required
ssl_server_cert_file = {{.Cert}}
ssl_server_key_file = {{.Key}}
ssl_min_protocol = TLSv1.2
{{- range .SNI}}
local_name {{.Host}} {
  ssl_server_cert_file = {{.Chain}}
  ssl_server_key_file = {{.Key}}
}
{{- end}}
auth_mechanisms = plain login
recipient_delimiter = +
namespace inbox {
  mailbox Drafts {
    auto = subscribe
  }
  mailbox Junk {
    auto = subscribe
  }
  mailbox Trash {
    auto = subscribe
  }
  mailbox Sent {
    auto = subscribe
  }
}
{{- if .SieveBefore}}
# Sieve on delivery: the panel's script (spam into Junk), then the
# mailbox's own (filters and vacation replies the panel writes).
protocol lmtp {
  mail_plugins {
    sieve = yes
  }
}
sieve_script personal {
  driver = file
  path = ~/.dovecot.sieve
}
sieve_script mycpanel {
  type = before
  driver = file
  path = {{.SieveBefore}}
}
sieve_max_redirects = 4
sieve_vacation_min_period = 1d
{{- end}}
`)),
}

// quotaField is the passwd-file extra field giving a mailbox its quota.
func quotaField(version string, mb int) string {
	if mb <= 0 {
		return ""
	}
	if version == "2.3" {
		return "userdb_quota_rule=*:storage=" + strconv.Itoa(mb) + "M"
	}
	return "userdb_quota_storage_size=" + strconv.Itoa(mb) + "M"
}

func (m *Manager) renderDovecot(s Setup, sni []sniEntry) (auth, main string) {
	v := m.DovecotVersion
	if dovecotAuth[v] == nil {
		v = "2.4"
	}
	cert, key := m.certPaths(s)
	d := dovecotData{Passwd: m.PasswdFile, Cert: cert, Key: key}
	if m.sieveOn() {
		d.SieveBefore = m.beforeScript()
	}
	if len(sni) > 1 {
		d.SNI = sni[1:] // the first is the default certificate
	}
	var a, b bytes.Buffer
	dovecotAuth[v].Execute(&a, d)
	dovecotMain[v].Execute(&b, d)
	return a.String(), b.String()
}

var dkimConfTmpl = template.Must(template.New("dkim").Parse(`# ` + marker + ` (do not edit: changes are overwritten)
# DKIM signing for the panel's mail domains (mail from authenticated
# senders and from this host); incoming signatures are verified.
Syslog yes
SyslogSuccess yes
UMask 007
UserID opendkim:opendkim
Mode sv
Socket inet:{{.Port}}@127.0.0.1
Canonicalization relaxed/simple
OversignHeaders From
KeyTable file:{{.Dir}}/KeyTable
SigningTable refile:{{.Dir}}/SigningTable
InternalHosts {{.Dir}}/TrustedHosts
ExternalIgnoreList {{.Dir}}/TrustedHosts
MTA ORIGINATING
`))

var dkimUnitTmpl = template.Must(template.New("unit").Parse(`# ` + marker + ` (do not edit: changes are overwritten)
[Unit]
Description=mycpanel DKIM signing (OpenDKIM)
After=network-online.target
Before=postfix.service

[Service]
Type=simple
ExecStart={{.Bin}} -f -x {{.Conf}}
ExecReload=/bin/kill -USR1 $MAINPID
Restart=on-failure

[Install]
WantedBy=multi-user.target
`))

func (m *Manager) renderDKIMConf() (conf, unit string) {
	var a, b bytes.Buffer
	dkimConfTmpl.Execute(&a, map[string]any{"Port": dkimPort, "Dir": m.DKIMDir})
	dkimUnitTmpl.Execute(&b, map[string]any{"Bin": m.OpenDKIM, "Conf": m.dkimConfPath()})
	return a.String(), b.String()
}
