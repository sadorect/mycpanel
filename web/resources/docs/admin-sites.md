# Sites, users & plans

## Users

**Users** lists everyone with access. People register themselves on the
sign-in page; the first administrator is created on the server with
`php artisan mycpanel:make-admin`. Administrators can:

**Allow new sign-ups**, at the top of the page, opens or closes the sign-up
page. When it is off, nobody can create an account themselves; existing
accounts keep working. To add someone, turn it on, let them sign up, and
turn it off again.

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
3. Choose what visitors see until something is published: the default page
   (the domain and a short notice) or, with the switch off, a blank page.
   Installing WordPress or importing a site replaces it; otherwise replace or
   delete the index file yourself.
4. Look at the preview, then create.

Per site: **HTTPS** (Let's Encrypt over HTTP or DNS, wildcard
certificates, or an upload), **Settings** (PHP version and limits),
**Aliases**, and **Delete** (optionally with the system account and all its
files, which cannot be undone).

For domains whose DNS is elsewhere, certificates by DNS can use a stored
Cloudflare or Route 53 account, or a CNAME from `_acme-challenge` into a
zone hosted here.

## System accounts without sites

When a site is deleted without its system user, and it was that
account's last site, the account and its files stay on the server. They
are listed under **System accounts without sites** on the Domains page and
still belong to their owner:

- create a site for the same owner with that system user to use it again;
- or **Delete with its files**: the account, its home directory, cron
  jobs and SFTP keys are removed (type the name to confirm; it cannot be
  undone). Databases of the account must be deleted first.

## Deleting a customer

Customers delete their own panel account under **Settings**, and only
once they own nothing on the server: no sites, databases or kept system
accounts. Delete those first (sites with **Delete** on this page,
databases on **Databases**, kept accounts as above).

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
