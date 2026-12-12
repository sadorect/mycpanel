# Git deploy

**Git deploy** publishes a site from a branch of a Git repository. Each
deploy builds into a new folder; the site switches to it only when the
build succeeds, and you can go back to an earlier release in one click.

## Setting it up

1. Open **Git deploy**, pick the site and click **Set up Git deploys**.
2. Enter the **repository** (`git@github.com:you/site.git`, an `ssh://`
   address, or `https://` for a public repository) and the **branch**.
3. Choose the **kind of project**: it fills in the build commands, the
   shared files and the health check, which you can change.
4. Save. The panel makes a **deploy key** for the site: add it to the
   repository as a read-only deploy key (GitHub: *Settings > Deploy keys*;
   GitLab: *Settings > Repository > Deploy keys*).
5. Click **Check access**. The first connection pins the Git host's SSH
   keys; compare the fingerprints shown with the ones your host publishes.
6. Click **Deploy now**.

For a **Laravel** site, set the site's web folder to `public` under
**My sites > Settings** first, then put your production settings in
`deploy/shared/.env` (with the **Files** page) after the first deploy.

## What a deploy does

1. Fetches the branch (only what changed since the last deploy).
2. Unpacks the commit into `deploy/releases/DATE-COMMIT` (without `.git`).
3. Links the **shared** files and folders from `deploy/shared/`, so
   `.env`, uploads and `storage/` survive deploys. The first deploy takes
   them from the repository if it has them, or creates them empty.
4. Runs the **build commands** with `sh -e` in the new folder, as the
   site's account and within its limits. `php` is the site's PHP version;
   `RELEASE_DIR`, `SHARED_DIR`, `COMMIT`, `BRANCH` and `DOMAIN` are set.
   If a command fails or runs over the time limit, the deploy stops and
   the live site is not changed.
5. Switches `public_html` to the new folder in one step, reloads PHP and
   restarts the site's [apps](apps) (queue workers, Octane…).
6. Asks the **health check path** (like `/up`). If the site answers with
   an error (500 and up) or not at all, the previous release goes live
   again.
7. Removes old releases beyond the number to keep.

The first deploy keeps the site's previous files as the release
`before-deploy`, so you can go back to them.

Every deploy has a **log**; a failed deploy also raises an alert.

## Deploying on push

Under **Webhook**, copy the payload URL and the secret to your Git host
(GitHub: *Settings > Webhooks*, content type `application/json`, push
events; GitLab: *Settings > Webhooks*, the secret as the token; Gitea and
Forgejo work like GitHub). Pushes to the deployed branch then start a
deploy when **Deploy automatically** is on. Pushes that come while a
deploy is waiting join it.

## Going back

Under **Releases**, **Make live** switches the site to an earlier release
at once. Database migrations are not undone: write migrations that the
previous release can live with. **Deploy again** on a deploy in the list
builds that commit afresh.

## Turning it off

**Turn off** makes the live release the site's real `public_html` again,
with the shared files moved back into it, and removes the other releases,
the deploy key and the repository cache. The site keeps working.

## Good to know

- Builds need their tools on the server: `git` and Composer come with the
  panel; for `npm` builds, ask your administrator to install Node.js.
- Releases count against your disk quota; keep fewer if space is tight.
- A site published from Git cannot have WordPress installed by the panel.
- With the [API](api), `POST /api/v1/sites/DOMAIN/deploy` starts a deploy
  and `GET /api/v1/sites/DOMAIN/deployments` lists them.
