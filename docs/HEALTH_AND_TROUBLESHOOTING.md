# Health and Troubleshooting

This guide helps diagnose environment and runtime issues in development.

## Health Endpoint

- GET /api/admin/health (admin only)
- Returns db/redis/smtp ok flags and error messages if any.
- Use this before debugging deeper.

## Mail Delivery (Mailpit)

- Dev SMTP: host localhost, port 1025, no auth by default.
- Verify: open http://localhost:8025 and check inbound emails.
- Common errors:
  - ECONNREFUSED localhost:1025 → Mailpit not running.
  - ETIMEDOUT → firewall/network issue.
  - Auth errors → ensure EMAIL_USER/PASS unset for Mailpit.
- Fixes:
  - Start Mailpit; confirm port 1025 listening.
  - Ensure backend .env EMAIL_HOST=localhost, EMAIL_PORT=1025.

## Database (Postgres)

- Ensure DB connection URL is correct in backend .env.
- Common errors:
  - Connection refused → Postgres not running or wrong port.
  - Auth failed → invalid credentials.
- Fixes:
  - Start Postgres; run migrations/seed if applicable.

## Redis

- Ensure Redis is running and reachable (REDIS_URL in .env).
- Common errors: connection refused/timeouts.

## File Uploads/Edits

- Ensure FILE_ROOT exists and is writable (backend/storage/... is typical).
- Upload failures:
  - 400 unsafe path → path escapes root; normalize inputs.
  - 500 ENOENT → parent dir missing; create via mkdir endpoint.
- Edit/save: enable makeBackup to generate .bak on write for safety.

## Auth and Sessions

- 401 mid-session → token expired; login again; Axios interceptor should redirect to /login.
- 403 on file admin override → only admins may specify userId.
- Captcha failures → fetch new token via GET /api/auth/captcha.

## CORS and URLs

- Ensure FRONTEND_URL and CORS config align; avoid double /api in Axios baseURL.

## Resetting State (Dev)

- Clear Redis keys used for captcha/ratelimiting.
- Reset DB tables for users and file_audit if needed.
- Remove backend/storage public files to start fresh (be careful).

## Environment Variables (Backend)

- DB_URL=postgres://...
- REDIS_URL=redis://...
- JWT_SECRET=changeme
- EMAIL_HOST=localhost
- EMAIL_PORT=1025
- FRONTEND_URL=http://localhost:5173
- FILE_ROOT=./storage/public/files

## Support Tools

- Admin Users page shows DB/Redis/SMTP health chips and a refresh control.
- File Audit viewer helps trace actions by user/time/path.
