# Getting Started (Local Dev)

## Prereqs

- Node.js 18+
- PostgreSQL running locally (db: controlpanel, user: admin, pass: adminpass)
- Redis running locally
- Mailpit (SMTP localhost:1025, UI http://localhost:8025)

## Backend

1. Copy `backend/.env` and ensure:
   - PORT=4000
   - PG\_\* match your local DB
   - EMAIL_HOST=localhost
   - EMAIL_PORT=1025
   - EMAIL_USER=null, EMAIL_PASS=null
   - FRONTEND_URL=http://localhost:3000
2. Install deps and run:
   - `npm install`
   - `npm start`

## Frontend

1. In `frontend/`, run:
   - `npm install`
   - `npm start`

## Test Flows

- Register -> Activate via Mailpit -> Login -> Dashboard
- Forgot/Reset Password via email
- Login without activation -> Resend Activation from Login page
