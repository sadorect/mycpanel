# Running the server

## Setup

**Setup** lists what is left to do on a new server: the panel's own
certificate, background workers, mail, reverse DNS, port 25, disk quotas
and off-site backups. When everything is done it says so.

## Updates

**Updates** shows the installed and the available version with its release
notes. **Update now** installs a release; you can also turn on automatic
updates and choose the channel (stable or beta). Only releases signed with
the project's release key are installed. Before updating, the panel's
settings, database and programs are backed up, and if anything fails they
are put back. Sites are never touched by an update.

## Monitoring

**Monitoring** shows CPU, memory, disks, load, the busiest processes and
the services. Services can be started, stopped, restarted and reloaded;
their configuration is tested first, and critical services ask for their
name before a stop. SSH can only be reloaded.

## Alerts

**Alerts** lists problems the panel noticed: the host agent not
answering, disks filling up, failed services, accounts near their disk
quota, apps that crash or keep restarting, certificate problems and failed
backups. Alerts resolve themselves when the problem is gone. Alerts are
e-mailed to administrators (and to site owners for their sites) when a
mailer is configured, and can be sent to a webhook. The sidebar shows how
many are open.

### Telegram

Create a bot with **@BotFather** in Telegram and paste its token under
**Telegram** on the Alerts page. The panel checks the token with Telegram
before saving it, and keeps it encrypted. Then everyone who wants alerts
there connects the bot under *Settings > Notifications*. Administrators get
every alert; site owners get the alerts about their own sites. You can also
enter a **group chat** id for the whole team: add the bot to the group
first. **Send a test message** shows whether each chat can be reached.

### Outside heartbeat

A server that is down cannot send its own alert. Create a check at
healthchecks.io (or your own Healthchecks
server) with a period of 1 minute and a grace time of a few minutes. Set up
how it should tell you there (Telegram, e-mail, ...) and paste the check's
**ping URL** under **Outside heartbeat**. The panel pings it once to test
it, then every minute. When the pings stop because the server, the panel
or its scheduler is down, the heartbeat service raises the alarm. If the
panel itself cannot reach the URL for 10 minutes, it raises an alert.

## Firewall

**Firewall** opens the ports the server's features need, plus rules of
your own (a port or range, TCP or UDP, optionally from given addresses
only), and blocks addresses. SSH is always open.

Every change is applied, then **confirmed by your browser**. If a change
cuts you off, it is undone after 2 minutes by itself.

Repeated failed logins (SSH, mail, this panel) are banned for a while by
fail2ban; the page lists banned addresses and can unban them.

## Backup settings

**Backup settings** sets the off-site destination (S3 or a compatible
service; tested before it is saved) and backup schedules: daily or weekly,
one site or all, how many to keep, with or without databases.

**Restore tests** restore each site's newest backup (at the destination its
last backup went to) into a scratch folder and scratch databases every 7
days, or the number of days you set (0 turns them off). They run at 04:30
on the backups queue, one at a time like backups. A failed test raises an
alert for the admins and the site's owner. The list shows each site's
latest result.

## AI assistance

**AI assistance** turns on "Explain this error": buttons on site error
logs, failed deploys and alerts that send the error, with secrets removed,
to an AI and show the likely cause and fix (see Logs & statistics for
exactly what is sent). It is off until you choose a provider:

- **Anthropic API**: an API key from the Claude Console, billed per use to
  that account, and the model (Claude Opus 5.5 by default).
- **claude-web Jobs API**: the https address of a claude-web server that
  has the `error_explain` profile, and an app key allowed to use it.
  **Check the key** confirms both, at no cost.

Keys are stored encrypted and not shown again. Each user may ask for a set
number of explanations a month (30 unless you change it); answers reused
for the same text do not count. The page lists recent explanations with
their token use or cost. Explanations are kept 90 days.

## Mail & DNS settings

- **Mail**: turn mail on, the mail server's host name and certificate,
  message size limit, sending limits, spam filtering and webmail.
- **DNS**: the server's name servers (with glue addresses), secondary
  servers allowed to transfer zones, and the zone defaults.

## Logs and audit log

**Logs** shows the server's service logs. **Audit log** records every
change, who made it, when and from where.

## The release signing key

Releases are signed. Whoever publishes releases keeps the private signing
key secret and backed up: servers refuse updates that are not signed with
it.
