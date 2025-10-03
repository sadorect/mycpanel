# Phase 2: File Management System - Technical Design (Draft)

## Overview

Implement a complete file manager with upload/download, directory navigation, and basic file operations.

## Scope (MVP)

- Browse a configured root directory (server-side)
- List files/folders with size/date
- Create/rename/delete files and folders
- Upload single & multiple files
- Download file; download folder as zip
- Simple text editor for small files

## API (proposed)

- GET /api/files?path=
- POST /api/files/upload (multipart)
- POST /api/files/mkdir
- POST /api/files/rename
- DELETE /api/files
- GET /api/files/download?path=
- GET /api/files/zip?path=

## Security

- Enforce user’s root; prevent path traversal
- Size limits; MIME checks
- Auth required; RBAC hooks for admin-only ops

## Data Model

- Filesystem-backed; optional DB audit table: file_audit(user_id, action, path, ts)

## Error Handling

- Standard JSON errors, clear messages for permissions/not found

## Testing

- Unit tests for path sanitization
- Integration tests for CRUD & uploads

## Open Questions

- Per-user roots vs single shared root?
- Quotas and disk usage reporting
