# Control Panel Monorepo

This repository contains the source code for a modular web-based admin control panel.

## Structure

- `backend/` - API server (Node.js/Express or Python/FastAPI)
- `frontend/` - React.js/TypeScript client
- `shared/` - Shared utilities and types
- `docker/` - Docker configurations
- `docs/` - Documentation
- `scripts/` - Build and deployment scripts
- `tests/` - Integration and e2e tests

## Direction

Moving to a Laravel control plane (`web/`) plus a Go host agent (`agent/`).
See `docs/ARCHITECTURE.md`. `backend/` and `frontend/` are the legacy Node/React prototype.

## Getting Started

See `docs/GETTING_STARTED.md` for local setup and test flows.

## Docs

- Phase 1 overview: `docs/PHASE1_AUTH_OVERVIEW.md`
- Phase 1 technical design: `docs/PHASE1_AUTH_TECH_DESIGN.md`
- Phase 1 status: `docs/PHASE1_STATUS.md`
- Phase 2 (draft) technical design: `docs/PHASE2_FILE_MGMT_TECH_DESIGN.md`

Additional docs:

- Documentation index: `docs/README.md`
- Development progress/status: `docs/DEVELOPMENT_PROGRESS.md`
- API reference: `docs/API_REFERENCE.md`
- RBAC and permissions: `docs/RBAC_AND_PERMISSIONS.md`
- Health and troubleshooting: `docs/HEALTH_AND_TROUBLESHOOTING.md`
