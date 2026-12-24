# Redirects & access

**Redirects & access** sets a site's own web rules. All changes are saved
together and tested by the web server before they go live.

## Preferred address

Choose whether the site answers on `DOMAIN`, `www.DOMAIN` or both. The
other form is redirected permanently. With HTTPS, the preferred address
must be covered by the certificate.

## Redirects

Send a path to another path of the site or to another address:

- **301** (permanent) or **302** (temporary);
- optionally **with everything below it**: `/old/page` then goes to
  `TARGET/page`.

The query string is kept.

## Protected folders

Ask for a user name and password before showing a folder and everything
below it (`/` protects the whole site). Add users with passwords; leave a
password empty to keep a user's current one. Passwords are stored only as
hashes.

## Error pages

Show a page of your own site, such as `/404.html`, instead of the server's
page for an error (404, 403, 500, 503 and others). PHP apps such as
WordPress or Laravel show their own error pages anyway.

## .htaccess files

`.htaccess` files are not used. On a server with Apache an administrator can
turn them on for one site, at the bottom of this page. Apache applies them
with access to every site on the server, so whoever can change that site's
files could reach the files of all the others: turn them on only for an
owner you trust with that, and when the settings above are not enough. nginx
never reads these files. A staging copy or a site restored after it was
deleted starts with them off.
