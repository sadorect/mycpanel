# Your account & security

Open **Settings** from the menu with your name.

## Profile

Change your name and e-mail address. When you change the address, the
panel sends a link to verify the new one.

## Security

Security settings ask for your password again first.

- **Password**: change it.
- **Two-factor authentication**: scan the QR code with an authenticator
  app and confirm with a code. Store the **recovery codes** somewhere safe;
  each works once if you lose your phone.
- **Passkeys**: sign in with your fingerprint, face or a security key
  instead of a password.

Administrators must use two-factor authentication or a passkey.

## Notifications

Alerts about your sites (failed backups, certificate problems, crashing
apps...) are e-mailed to you. To get them on Telegram as well, open
*Settings > Notifications*, click **Connect Telegram**, then open the bot
and press **Start**. The page notices this by itself. **Disconnect** stops
the messages. This option appears once your administrator has set up a
Telegram bot.

## Appearance

Light, dark or the system's setting.

## Deleting your account

Your account can only be deleted once nothing of yours is left on the
server: no sites (with their mail, DNS zones, apps and backups), no
databases and no system accounts kept with their files. Until then,
Settings lists what is left; ask your administrator to remove it.

Deleting the account (it asks for your password) also removes your
passkeys, two-factor settings, API tokens and sessions. It cannot be
undone. The audit log keeps its record of what you did.

## Audit log

Everything that changes something (sites, databases, mail, settings,
sign-ins) is recorded with who did it, when and from where. Administrators
can read the audit log.
