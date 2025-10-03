# RBAC and Permissions

Roles:

- Admin (roleId = 1)
- User (roleId = 2, default)

Principles:

- Users have full CRUD rights within their own file root only.
- Admins can operate on any user's file root by supplying userId.
- APIs enforce server-side checks regardless of UI visibility.
- All auth-protected routes require a valid JWT.

## File Operations

- Users: may list/mkdir/upload/rename/delete/download/zip/raw/text/write within their root. No userId param allowed.
- Admins: same operations; may specify userId to target another user's root. Omitting userId targets their own root.
- Safe paths: All file paths are sanitized and resolved against the target user's root; traversal outside is rejected (400).

## Admin Management

- Endpoints under /api/admin require admin role.
- Actions: activate/deactivate account, change role, resend activation, send reset, view file audit, check system health.
- All admin actions are audit-worthy; changes should be traceable by userId and timestamp.

## UI Visibility

- Admin-only navigation items (e.g., Users) are shown based on the cached profile's roleId.
- Admin-only per-user file actions (browse-as-user selector) appear only for admins.
- Non-admins never see cross-user controls.

## Error Modes

- 401: Missing/invalid token or expired session.
- 403: Authenticated but lacks permissions (e.g., non-admin with userId, or /admin/\*).
- 400: Invalid inputs, unsafe paths, or disallowed operations.

## Security Notes

- JWT is required on all protected endpoints; Axios interceptor handles 401 by logging out.
- Rate limiting and stricter input validation are planned; avoid exposing high-volume endpoints without them in production.
- Password policy enforcement recommended server-side (length/entropy/history).
