# My sites

**My sites** lists every site you own with its address, PHP version (or
"Static site" when PHP is off) and the account it runs as.

## How a site is laid out

Each customer has a system account. Every site lives in its own folder of
that account:

| Path | What it is |
|---|---|
| `~/domains/DOMAIN/public_html` | the site's files; the web root (or a folder inside it, such as `public` for Laravel) |
| `~/logs` | cron output of the account |

The site's access, error and PHP logs are on its **Logs & statistics** page,
rotated daily and kept 14 days.

PHP runs as your account, only inside your home folder, so one site cannot
read another customer's files. A new site starts with a small welcome page;
replace it with your own files.

Some things are never served, whatever is in the folder: hidden files and
folders (`.env`, `.git`) and links to files of another account. `.htaccess`
files are not used unless your administrator turned them on for the site: set redirects,
protected folders and error pages in the panel. Addresses that match no file
go to `index.php`, so WordPress and Laravel links work as they are.

## HTTPS, PHP version and aliases

An administrator sets these for a site on the **Domains** page:

- **HTTPS**: a free Let's Encrypt certificate (renewed automatically) or an
  uploaded certificate. HTTP is then redirected to HTTPS.
- **PHP version** and limits such as memory, upload size and execution
  time.
- **Aliases**: other domains that show the same site (listed under the site
  as "Also served as").

## Resource usage

Under **Resource usage** you see your account's memory, processes, CPU
time and disk use against its limits.

## Uploading files with SFTP

Use any SFTP program (FileZilla, WinSCP, `sftp`) with the host, port and
user shown under **SFTP (file upload)**. You sign in with an SSH key or, if
the server allows it, a password:

- **Add a public key**: paste the contents of your `.pub` file, for
  example `~/.ssh/id_ed25519.pub`.
- **Set password**: generates a password and shows it once.

After signing in you see your home folder as `/`; your sites are in
`/domains/DOMAIN/`. The top level itself is read-only. Without SFTP you can
use the **Files** page in the browser.

## Databases of a site

Your databases are listed here too, with the host, port, database name and
user your application needs. See [Databases](databases).
