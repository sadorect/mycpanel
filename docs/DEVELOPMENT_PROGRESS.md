# Development Progress and Status

Date: 2025-10-03

This document tracks scope, what’s done, what’s pending, and how to verify each part. It’s the single source of truth for implementation status.

## Scope overview

- Phase 1: Authentication (register/login/activation/resend/reset, profile)
- Security add-ons: math captcha, availability checks, strength meter, change password
- Phase 2: File manager (per-user roots, list/mkdir/upload/rename/delete, preview/edit, zip, audit)
- Admin: manage users, browse other users’ files, file audit, system health
- App shell: layout, navigation, route guards, Axios interceptors

## Completed (✅)

- Auth endpoints: register, login, activate, resend activation, forgot/reset password, profile
- Captcha endpoint and enforcement on register/login/forgot/reset
- Username/email availability check endpoint
- Change password endpoint (authenticated)
- Frontend auth pages: captcha integration; login/register/forgot/reset UIs; strength meter on register/reset; debounced availability on register; keyboard accessibility
- App shell: responsive layout with drawer
- Route guards and AuthProvider; shared Axios with 401 handling
- File manager backend: per-user safe roots; list/mkdir/upload/rename/delete; tokenized download/zip/raw; text preview; write with optional backup; audit logging
- File manager frontend: browse, breadcrumb, upload (button + DnD), mkdir, rename, delete, preview (image/pdf/text), edit+save, pagination slice, upload progress
- RBAC: user full rights within own root; admin override across users via userId param
- Admin user management endpoints (list, activate/deactivate, change role, resend activation, send reset)
- Admin UI: Users page with compact Action dropdown + confirmation; browse-as-user and root preview; file audit viewer
- System health endpoint (DB/Redis/SMTP) and health chips in Admin UI

## In progress / Planned (⏭️)

- Files: server-side pagination/sorting; multi-select bulk ops; virtualization for large dirs; trash/restore; quotas
- Admin UI: toasts for action success/failure; user search/filter/sort
- Security: rate limiting; backend input validation (zod/joi); password policy enforcement
- Audit: auth audit (logins, resets, role changes) alongside file audit
- Email: HTML templates (activation/reset), “test email” button in Admin
- Tests: backend unit/integration; minimal frontend tests for auth and file actions
- Docs: expand API examples; add ERD/diagrams

## Verification checklist

- Mail delivery: Use Mailpit (SMTP 1025) and confirm emails appear at http://localhost:8025
- Captcha: login/register/forgot/reset fail without correct answer; GET /api/auth/captcha returns token+prompt
- Availability: GET /api/auth/check?email=… returns emailExists; same for username
- Change password: POST /api/auth/change-password with currentPassword/newPassword
- Files (user): CRUD inside own root; zip/download; previews; write with backup creates .bak
- Files (admin): Provide userId to operate on other users’ roots; UI selector relays userId
- Admin management: activate/deactivate, role change, resend activation, send reset (with confirm)
- Health: GET /api/admin/health shows db/redis/smtp ok or error
- Route guards: unauthenticated access redirects to /login; 401 mid-session triggers logout

## References

- See API_REFERENCE.md for endpoint details and examples.
- See RBAC_AND_PERMISSIONS.md for role behavior and constraints.
- See HEALTH_AND_TROUBLESHOOTING.md for diagnosing infra issues.

---

# Requirements coverage

- Captcha on all auth flows: Done
- Strength meter on register/reset: Done
- Debounced availability checks: Done
- Keyboard accessibility: Done
- Profile enhancements (badges/change-password): Done
- Per-user file rights; admin cross-user access: Done
- Admin users management and audit: Done (baseline)
- Route guards + Axios interceptors: Done
- Health diagnostics: Done
