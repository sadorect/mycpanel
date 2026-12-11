# Cron jobs

**Cron jobs** runs commands on a schedule as your account.

- **Schedule**: five fields, `minute hour day month weekday`, for example
  `*/5 * * * *` (every 5 minutes) or `0 3 * * *` (03:00 every day), or a
  shortcut such as `@daily` or `@hourly`.
- **Command**: runs from your home folder, for example
  `php ~/domains/example.com/public_html/artisan schedule:run`.
- **Timeout**: a run is stopped after this many minutes (default 60).
- **Allow overlapping runs**: off by default, so a run is skipped while
  the previous one is still busy.

Output is appended to `~/logs/cron.log`. Jobs can be paused without
deleting them. Your plan may limit how many jobs you have.
