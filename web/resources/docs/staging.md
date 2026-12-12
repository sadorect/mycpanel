# Staging copies

**Staging** copies a site to a second, password-protected site, such as
`staging.example.com`, where you can try updates, new plugins or a
redesign without touching the live site. When you are happy with the
copy, push it back to the live site.

## Making a copy

Choose the site, the address of the copy (`staging` by default) and the
databases to copy. The databases the site's `wp-config.php` or `.env`
uses are ticked for you. The panel then:

1. creates the copy as a new site of the same account, with the same PHP
   version and web folder;
2. creates an empty copy of each chosen database, named like the original
   with `_stg` added;
3. copies the site's files (its logs stay behind) and the databases'
   contents. In MySQL databases, addresses of the live site
   (`https://example.com`, also `www.`) become the copy's address.
   WordPress's serialized settings stay valid;
4. points the copy's `wp-config.php` or `.env` at the copied databases and
   changes the site address in them;
5. puts a password in front of the whole copy, so visitors and search
   engines stay out;
6. when the domain's DNS is hosted here, adds an address record for the
   copy. Otherwise, point the copy's name at the server yourself;
7. when the live site has HTTPS, requests a certificate for the copy.

When it is ready, click **Show password**. It is shown **once**. **New
password** sets another.

Good to know:

- The copy counts as a site, and its databases count against your plan.
- A site published from **Git** gets copies of its databases only. Deploy
  your branch to the copy from the Git deploy page.
- PostgreSQL databases are copied as they are, without address changes.
- Config other than `wp-config.php` and `.env` (`DB_DATABASE`,
  `DB_USERNAME`, `DB_PASSWORD`) is not changed. The page warns you when a
  config file still uses a database that was not copied: such a copy
  would change the live data.
- Mail, DNS records and cron jobs are not copied.

## Pushing to the live site

**Push to live** lets you choose the files, the databases, or both, and
the address the databases should use again (`example.com` or
`www.example.com`). **Preview** lists every step. Type the domain to
confirm.

1. The live site is **backed up** first (files and the chosen databases).
   You find this backup on the Backups page.
2. The live files are replaced by the copy's files. The live
   `wp-config.php` and `.env` stay as they are, so the live site keeps its
   own database passwords. The previous files are also kept beside the
   site until the next restore.
3. Each chosen live database is dumped, then replaced by its copy, with
   the copy's address changed back.

If any step fails, everything is put back and the live site is unchanged.
Orders or comments the live site received after the copy was made are
lost when you push its database. In that case, push the files only and
redo the database changes on the live site.

## Deleting the copy

**Delete copy** removes the copy's site, its databases (each is dumped
first, like any deleted database) and the address record the panel
added. The live site is not touched.
