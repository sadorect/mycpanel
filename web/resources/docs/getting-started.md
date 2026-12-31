# Getting started

{panel} runs websites, databases, mail and DNS on this server. This guide
explains each page in the order of the sidebar. Pages marked
**Administration** are visible to administrators only.

## Signing in

Sign in with your e-mail address and password, or with a passkey. If you
turned on two-factor authentication, the panel then asks for the 6-digit
code from your authenticator app (or a recovery code). After 5 failed
attempts in a minute you have to wait before trying again, and repeated
failures can get your address blocked by the server for a while.

New users register on the sign-in page (if an administrator allows sign-ups) and verify their e-mail address;
an administrator then gives them sites.

Administrators must have two-factor authentication or a passkey: until
they set one up, every page sends them to **Settings > Security**.

## Who can do what

- **Customers** see and manage only their own sites and what belongs to
  them: files, databases, mail, DNS zones, backups, cron jobs and apps.
- **Administrators** also create sites and databases, manage users and
  plans, and look after the server itself.

Sites are created by an administrator. If you have no site yet, the
dashboard says so: ask your administrator for one.

## The dashboard

The dashboard shows your sites at a glance and, if you are on a hosting
plan, how much of it you use: sites, databases, mailboxes, cron jobs and
apps against your plan's maximums. When something is at its limit, the
page where you would create it says so.

## How changes are made

Most changes are checked before they happen. Where a change could break
something (a site's settings, a restore, a deletion) the panel shows a
preview of what will happen first, and for deletions asks you to type the
name. Changes that take a while (certificates, backups, imports,
WordPress installs) run in the background; the page updates by itself.

Passwords the panel generates (databases, mailboxes, SFTP, WordPress) are
**shown once**. Copy them when they appear: they are not stored anywhere
you can read them later, and you can only set a new one.
