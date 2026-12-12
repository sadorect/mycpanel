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

## Restore tests

A backup only helps if it can be restored. Regularly (weekly unless your
administrator chose otherwise), and whenever you click **Test the newest
backup now**, the panel restores the site's newest backup to a temporary
place on the server and checks it:

- every file of the backup matches the checksum recorded when it was made;
- the files archive unpacks completely;
- each database dump loads into a temporary database, and its tables are
  counted;
- mail settings and DNS zones in the backup can be read.

Everything made for the test is removed again; your site and its databases
are not touched. The result is shown under **Restore test**. If a test
fails, you and the administrators get an alert. The next test that passes
closes it.

