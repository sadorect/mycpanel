# Sites, users & plans

## Users

**Users** lists everyone with access. People register themselves on the
sign-in page; the first administrator is created on the server with
`php artisan mycpanel:make-admin`. Administrators can:

- make a user an administrator, or a customer again;
- assign a **hosting plan**;
- disable an account (it can no longer sign in or use API tokens) and
  enable it again;
- send a password reset link, resend the verification e-mail or mark an
  address as verified.

At least one active administrator always remains.

## Hosting plans

A plan says what its customers may create. Leave a field empty for no
limit:

- maximum sites, databases, mailboxes, cron jobs and apps, and the largest
  mailbox;
- optionally CPU, memory, processes and disk for the customer's accounts.

Assigning a plan, changing its limits, or creating a site for a customer
applies the resource limits to their accounts. A plan that is in use cannot
be deleted. Customers without a plan have no limits.

## Domains

**Domains** creates and manages sites:

1. Enter the domain and choose the owner and the system account (one
   account never holds two customers' sites).
2. Choose PHP (version) or a static site and, optionally, a web folder
   such as `public`.
3. Look at the preview, then create.

Per site: **HTTPS** (Let's Encrypt over HTTP or DNS, wildcard
certificates, or an upload), **Settings** (PHP version and limits),
**Aliases**, and **Delete** (optionally with the system account and all its
files, which cannot be undone).

For domains whose DNS is elsewhere, certificates by DNS can use a stored
Cloudflare or Route 53 account, or a CNAME from `_acme-challenge` into a
zone hosted here.

## Databases

**Databases** creates MySQL/MariaDB or PostgreSQL databases for a
customer's account (named `ACCOUNT_NAME`), resets passwords and deletes
them (a final dump is kept).

## SFTP access

**SFTP access** turns SFTP on or off per account. Accounts are jailed in
their home folder.

## Resource limits

**Resource limits** sets defaults and per-account limits for CPU, memory,
processes and disk. Disk limits need quotas on the filesystem of `/home`;
the page says when they are not enforced.

## Import from Virtualmin

**Import from Virtualmin** reads a Virtualmin backup (upload it or pick a
file on the server), shows what it found, and creates the accounts, sites,
databases, mail and DNS zones. Database passwords are new: the page lists
which configuration files were updated.
