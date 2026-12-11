# DNS

**DNS** lets this server answer for your domains' DNS, so the panel keeps
the records your sites and mail need up to date. An administrator must set
up the server's name servers first.

## Hosting a domain's DNS

1. **Host DNS** for one of your domains.
2. At your registrar, set the **name servers** the page lists.
3. Wait for the change to spread (minutes to a day).

The panel maintains the records for the site, `www`, mail and the
certificate checks; they are marked as maintained by the panel. A record of
your own with the same name and type replaces it.

## Records

Add, change and delete records of your own: A, AAAA, CNAME, MX, TXT, CAA,
SRV and others. Names are relative to the domain: `@` is the domain itself,
`www` is `www.DOMAIN`. TXT values go without quotes; long values are split
for you. A TTL of 0 uses the zone default. Every change is checked before
the zone is reloaded.

## DNSSEC

**Turn DNSSEC on** signs the zone. Then give the **DS record** the page
shows to your registrar. Turn DNSSEC off at the registrar first, then
here; otherwise resolvers will reject the domain.

## Stopping

**Stop hosting this zone** removes it from this server (type the domain to
confirm). Move the DNS to another provider before doing so.
