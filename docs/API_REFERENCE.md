# API Reference

Base URL: http://localhost:3000/api
Auth: Bearer JWT in Authorization header unless noted.
Admin override on file endpoints: add query param userId=<uuid | numeric id> (admin only). Non-admins specifying userId will get 403.

Note: Shapes reflect the current implementation; minor fields may evolve. Errors return { error: string } and appropriate HTTP codes.

## Auth

### POST /auth/register

- Body: { email, username, password, captchaToken, captchaAnswer }
- Response: { message: "Activation email sent" }
- Errors: 400 captcha/validation, 409 email/username exists

### POST /auth/login

- Body: { emailOrUsername, password, captchaToken, captchaAnswer }
- Response: { token, user: { id, email, username, roleId, isActive } }
- Errors: 400 captcha, 401 invalid credentials, 403 inactive account

### POST /auth/logout

- Auth required
- Response: { success: true }

### GET /auth/profile

- Auth required
- Response: { id, email, username, roleId, isActive, createdAt }

### POST /auth/activate

- Body: { token }
- Response: { message: "Account activated" }

### POST /auth/resend-activation

- Body: { email }
- Response: { message: "Activation email sent" }

### POST /auth/forgot

- Body: { email, captchaToken, captchaAnswer }
- Response: { message: "Reset email sent" }

### POST /auth/reset

- Body: { token, newPassword }
- Response: { message: "Password updated" }

### POST /auth/change-password

- Auth required
- Body: { currentPassword, newPassword }
- Response: { message: "Password changed" }

### GET /auth/captcha

- Response: { token, prompt } // prompt like "What is 3 + 5?"

### GET /auth/check

- Query: email?=<email> or username?=<name>
- Response: { emailExists?: boolean, usernameExists?: boolean }

## Files

Common:

- Query param userId allowed for admins to operate on another user's root.
- All paths are absolute within the virtual user root, e.g., "/" or "/invoices/2024".

### GET /files/list

- Query: path=/some/dir&userId=...
- Response: { cwd: string, total: number, items: [ { name, type: 'dir'|'file', size, mtime } ] }

### POST /files/mkdir

- Body: { path: string, name: string, userId?: string }
- Response: { path: string } // new directory path

### POST /files/rename

- Body: { path: string, name: string, userId?: string }
- Response: { from: string, to: string }

### POST /files/delete

- Body: { paths: string[], userId?: string }
- Response: { deleted: number }

### POST /files/upload

- Multipart form-data: fields path=<targetDir>, userId (optional), file=<binary> (repeatable)
- Response: { uploaded: [ { name, size } ] }

### GET /files/download

- Query: path=/file.ext&userId=...
- Response: binary stream with appropriate Content-Type and Content-Disposition

### GET /files/zip

- Query: paths=/a&paths=/b&userId=...
- Response: zip stream of requested files/directories

### GET /files/raw

- Query: path=/file.ext&userId=...
- Response: inline raw stream for previews (images, pdf, text)

### GET /files/text

- Query: path=/file.txt&userId=...
- Response: { content: string, encoding: string }

### POST /files/write

- Body: { path: string, content: string, makeBackup?: boolean, userId?: string }
- Response: { saved: true, backupPath?: string }

## Admin

Requires admin role (roleId === 1).

### GET /admin/users

- Response: { items: [ { id, email, username, roleId, isActive, createdAt } ], total: number }

### POST /admin/users/:id/activate

- Response: { updated: true }

### POST /admin/users/:id/deactivate

- Response: { updated: true }

### POST /admin/users/:id/role

- Body: { roleId: 1 | 2 }
- Response: { updated: true }

### POST /admin/users/:id/resend-activation

- Response: { sent: true }

### POST /admin/users/:id/send-reset

- Response: { sent: true }

### GET /admin/file-audit

- Query: userId?, path?, action?='list|mkdir|upload|rename|delete|download|zip|raw|text|write', from?, to?, page?, pageSize?
- Response: { items: [ { id, userId, action, path, at, meta } ], total }

## Health

### GET /admin/health

- Response: {
  db: { ok: boolean, error?: string },
  redis: { ok: boolean, error?: string },
  smtp: { ok: boolean, error?: string }
  }

## Notes

- Non-admin attempts to pass userId receive 403.
- Safe path enforcement prevents directory traversal; paths must remain under the user's root.
- Email is sent via Mailpit in dev: SMTP host localhost port 1025. Use the Health endpoint to verify connectivity.
