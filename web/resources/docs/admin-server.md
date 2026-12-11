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
