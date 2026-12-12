# Apps

**Apps** keeps long-running processes of a site running: they start at
boot and restart if they stop.

| Kind | Runs |
|---|---|
| Laravel queue worker | `php artisan queue:work` with your extra arguments |
| Laravel Horizon | `php artisan horizon` |
| Laravel Reverb | the WebSocket server, reachable through the site |
| Laravel Octane | the app server, serving the site or a path of it |
| Your own app | any command: a Go or Rust binary, a Node server… |

## Settings

- **Folder** inside `~/domains/SITE/` to run in.
- **Path**: for apps that serve web requests, `/` serves the whole site
  through the app, `/api` only that path; leave it empty if the app is not
  reachable from outside. The panel picks a free port and passes it as
  `PORT` (and `HOST`).
- **Environment**: `NAME=value` lines, stored readable by root only.
- **Memory limit** in MB.

## Running

Start, stop and restart from the list, and look at the **output**. Workers
keep your code in memory: **restart them after deploying** new code
([Git deploy](deploy) restarts them for you). If an
app keeps crashing, administrators are alerted.
