# API tokens & REST API

Scripts and other tools can use your sites through a REST API at
`{url}/api/v1`.

## Creating a token

**Settings > API tokens** (asks for your password first):

1. Give the token a name, such as "deploy script".
2. Choose **Read only** or **Read and change**.
3. Choose when it expires: 30 days, 90 days, 1 year or never.
4. Copy the token. It is shown **once**.

The list shows when each token was last used. **Revoke** stops a token at
once. A token acts as you, on your own sites only: even an administrator's
token cannot administer the server.

## Calling the API

Send the token in the `Authorization` header and ask for JSON:

```
curl -H "Authorization: Bearer TOKEN" -H "Accept: application/json" \
     {url}/api/v1/sites
```

At most 120 requests a minute per token. Errors come as JSON with a
`message` (and `errors` for invalid input).

## Endpoints

| Method and path | Token | Does |
|---|---|---|
| `GET /me` | read | your account, this token, your plan's usage |
| `GET /sites` | read | your sites |
| `GET /sites/DOMAIN` | read | one site |
| `GET /sites/DOMAIN/stats?days=30` | read | daily statistics (1-90 days) |
| `GET /sites/DOMAIN/logs?file=access&lines=200&grep=TEXT` | read | the end of a log: `access`, `error`, `php-error` or `php-slow`; up to 2000 lines |
| `GET /sites/DOMAIN/mailboxes` | read | mailboxes with quota and use |
| `GET /databases` | read | your databases |
| `GET /sites/DOMAIN/deployments` | read | the last 20 Git deploys with their state |
| `GET /sites/DOMAIN/status` | read | one site at a glance: open alerts, newest deploy, backup and restore test |
| `GET /sites/DOMAIN/errors?lines=50` | read | the end of the error log and the PHP error log together (up to 500 lines each) |
| `GET /sites/DOMAIN/backups?destination=local` | read | backups at `local` or `s3`, recent backup runs, the newest restore test |
| `GET /alerts` | read | open alerts about your sites |
| `GET /wordpress/ID` | read | progress of a WordPress install |
| `POST /sites/DOMAIN/mailboxes` | change | create a mailbox: `local`, optional `quota_mb`; the answer holds its password, once |
| `DELETE /sites/DOMAIN/mailboxes/LOCAL` | change | delete a mailbox and its mail |
| `POST /sites/DOMAIN/backups` | change | back up now: optional `destination`, `keep`, `databases` (true/false); `409` while one is queued |
| `POST /sites/DOMAIN/wordpress` | change | start a WordPress install: `title`, `admin`, `email` |
| `POST /sites/DOMAIN/deploy` | change | deploy the branch's newest commit ([Git deploy](deploy) must be set up) |

### Example: create a mailbox

```
curl -X POST -H "Authorization: Bearer TOKEN" -H "Accept: application/json" \
     -d local=info -d quota_mb=1024 {url}/api/v1/sites/example.com/mailboxes
```

### Example: install WordPress

`POST /sites/DOMAIN/wordpress` answers `202` with an `id`. Ask
`GET /wordpress/ID` until `status` is `done` (or `failed`, with an
`error`). The first answer after it is done holds `admin_password`, once,
for a token that may change things.

Your plan's limits apply as in the panel, and changes made through the
API are recorded in the audit log with the token's name.

## AI assistants (MCP)

`mycpanel-mcp` lets an AI assistant that speaks the Model Context Protocol
(Claude Desktop, Claude Code and others) use your sites through this API:
it can list your sites, read their status, recent errors, logs,
statistics, alerts, mailboxes, deploys and backups, and with a token that
may change things also back up, deploy and create or delete mailboxes.
The assistant can do nothing the token cannot: use a **read only** token
unless you want it to change things, and everything it changes is in the
audit log under the token's name.

Get the program for your computer (`mycpanel-mcp-linux-amd64`,
`-darwin-arm64` for Apple silicon Macs, `-windows-amd64.exe`, ...) from the
same release as this panel, make it executable, and add it to the
assistant's MCP settings. For Claude Desktop (`claude_desktop_config.json`):

```
{
  "mcpServers": {
    "mycpanel": {
      "command": "/usr/local/bin/mycpanel-mcp",
      "env": {
        "MYCPANEL_URL": "{url}",
        "MYCPANEL_TOKEN": "TOKEN"
      }
    }
  }
}
```

For Claude Code: `claude mcp add mycpanel --env MYCPANEL_URL={url}
--env MYCPANEL_TOKEN=TOKEN -- /usr/local/bin/mycpanel-mcp`.

If the panel's certificate is self-signed, add `MYCPANEL_CA_FILE` with the
path of the certificate. The program only talks to this panel, over HTTPS.

Clients that connect to a URL instead can use
`mycpanel-mcp --panel {url} --http 127.0.0.1:8765`. It answers at
`/mcp`, and every request must carry the user's own token as
`Authorization: Bearer TOKEN`; it keeps no token itself. Put it behind
HTTPS before reaching it from another machine.

The assistant sees what the tools return: log lines, mailbox names, and a
new mailbox's password. Give it a token only if you are fine with that.

