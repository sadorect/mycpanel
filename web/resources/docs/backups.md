# Backups

**Backups** keeps copies of your sites. A backup contains:

- the site's files (without its logs);
- each of its databases;
- if mail is on: mailboxes with their mail, forwarders, filters and the
  DKIM key;
- if its DNS is hosted here: the zone's records.

Backups are stored **on this server** or **off-site** (S3), as your
administrator set up. Administrators can also schedule backups to run daily
or weekly.

## Making a backup

**Start backup** on a site; it runs in the background. Choose how many of
the newest backups of the site to keep here. **Download** a backup to keep
your own copy.

## Restoring

1. **Restore** a backup and choose what to put back: files, each
   database, mail, DNS.
2. **Check the backup**: it is verified (and downloaded first if it is
   off-site) and you see what would change. Nothing changes yet.
3. Type the domain to confirm.

If anything fails, the whole restore is undone. The files from before the
restore are kept beside the site until the next restore, and each database
is dumped before it is replaced. Mail and DNS are not chosen by default
because they replace everything that is there now.
