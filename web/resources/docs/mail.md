# Mail

**Mail** manages e-mail for your sites' domains. An administrator must
first set up mail on the server (**Mail & DNS settings**); until then the
page says so.

## Turning mail on

Choose a domain and turn mail on. The page then shows the **DNS records for
mail** (MX, SPF, DKIM and DMARC). If the domain's DNS is hosted here, they
are published for you; otherwise publish them where the domain's DNS is
hosted. **Check public DNS** tells you whether the world sees them.

## Mailboxes

- **New mailbox**: an address and an optional quota (0 = no quota). The
  password is shown once.
- **Reset password** and **Quota** can be changed later. The list shows
  how full each mailbox is.
- Sub-addresses work: `name+anything@domain` arrives in `name@domain`.
- Deleting a mailbox deletes all mail in it. This cannot be undone.

## Forwarders and catch-all

A **forwarder** delivers mail for an address to one or more other
addresses (one per line). A catch-all forwarder receives mail for addresses
that do not exist. Mail forwarded to other providers is rewritten so it
still passes their SPF checks.

If the site has aliases, **Receive mail for the aliases** makes every
mailbox and forwarder also receive mail at the alias domains.

## Spam, filters and out of office

- Spam is scored on arrival; likely spam goes to the mailbox's **Junk**
  folder.
- **Filters** sort arriving mail into folders or forward it, in order: the
  first filter that matches decides.
- **Out of office** answers each sender once per period you choose.
  Mailing lists, automatic mail and spam get no answer.

## Connecting a mail program

Under **Connection settings for mail programs**:

| | Port | Security |
|---|---|---|
| IMAP (incoming) | 993 | SSL/TLS |
| POP3 (incoming) | 995 | SSL/TLS |
| SMTP (sending) | 465 or 587 | SSL/TLS or STARTTLS, with login |

The user name is the full address. The server name is shown on the page;
if your site's certificate covers `mail.DOMAIN`, use that.

If the server offers **webmail**, its link is on the mail page.

To protect the server's reputation, administrators may limit how much
mail each account sends.
