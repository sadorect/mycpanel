# Logs & statistics

**Logs & statistics** shows your site's visitor numbers and logs, read from
the web server's own logs. No tracking script is added to your site.

## Statistics

For the last 7, 30 or 90 days:

- **Visitors**: different visitors (address and browser), bots excluded;
- **Page views** by people (not images, scripts or bots), requests, data
  sent and errors;
- a chart per day (switch to a table if you prefer);
- top pages, referring sites and missing (404) pages.

Daily summaries are kept without any visitor addresses, so statistics go
back further than the logs themselves (14 days).

## Logs

Choose a log and how many of the last lines to show, optionally only lines
containing a text:

| Log | Shows |
|---|---|
| Access | every request |
| Error | the web server's errors |
| PHP errors | PHP warnings and errors |
| PHP slow | scripts that took more than 5 seconds, with where they were |

## Explain this error

If your administrator has turned it on, the error logs have an **Explain
these errors** button, and failed Git deploys an **Explain** button. An AI
reads the error and suggests the likely cause and how to fix it. It can be
wrong: check before you change anything. It only reads; it never changes
your site.

What is sent to the AI provider your administrator chose:

- the last 60 lines of the log you are looking at (only those containing
  your search text, if you searched), or a failed deploy's error and the
  end of its log;
- your site's domain, PHP version and web folder, and whether it runs
  WordPress or Git deploys (and a Git site's build script).

Before anything is sent, passwords, keys, tokens, `.env` values, private
keys, credentials in addresses and long random-looking strings are
replaced by `[removed]`. **What was sent** under each answer shows the
exact text. Asking about the same lines again shows the earlier answer.
There is a monthly limit per account.

