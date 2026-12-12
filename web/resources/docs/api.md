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
| `GET /wordpress/ID` | read | progress of a WordPress install |
| `POST /sites/DOMAIN/mailboxes` | change | create a mailbox: `local`, optional `quota_mb`; the answer holds its password, once |
| `DELETE /sites/DOMAIN/mailboxes/LOCAL` | change | delete a mailbox and its mail |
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
