# resend

Set up a [Resend](https://resend.com) email domain from the command line: add the
domain, read the DNS records it needs, verify it, and mint an API key scoped to it.
Built on [`apikit`](../../libs/apikit/README.md), so any other Resend endpoint is a few
lines of TOML (`resend endpoints`, `resend call NAME`).

## Setup

```bash
resend init     # writes the [resend] table to ~/.config/agent-tools/config.toml
resend check    # lists one domain: proves the key is valid AND has Full access
```

The starter config reads the key from a file, so it is never copied into the config:

```toml
[accounts.main]
api_key_command = "cat ~/.config/resend/token"   # or api_key = "re_..." or api_key_env = "NAME"
```

Domains and keys need a **Full access** key. A "Sending access" key can only send mail
and gets a 401 here. Keep the token file at mode 600.

## Setting up a new domain

```bash
resend domain add example.com                # creates it; prints the DNS records to publish
#   ... publish the records at the DNS host (Cloudflare: `cloudflare dns add`) ...
resend domain verify example.com --wait 10m  # asks Resend to check, polls until verified or failed
resend keys create --name example.com --domain example.com --save ./example.token
resend send --from "Test <test@example.com>" --to you@yours.com --subject "It works" \
            --text "Sent from the new domain." --max-safety destructive
resend email get EMAIL_ID                    # last_event: delivered, bounced, ...
resend webhooks create --url https://example.com/webhooks/resend \
            --events email.delivered,email.bounced,email.complained --save ./webhook.secret
```

Sending a real email needs `--max-safety destructive`, like every command that cannot be undone.

`domain add` is safe to repeat: if the domain exists it says so and shows its records
instead of failing. Record names are relative to the domain (`resend._domainkey`,
`send`), the way Resend lists them.

## Commands

| Command | Does |
| --- | --- |
| `domains [--status verified]` | list domains: name, id, status, region. `verified` is the ones that are set up and ready to send |
| `domain add NAME [--region R] [--tls T] [--tracking-subdomain S] [--return-path S] [--open-tracking] [--click-tracking]` | create a domain (region cannot change later) |
| `domain records NAME` | the DNS records and each one's status |
| `domain get NAME` | the domain, its settings and records |
| `domain verify NAME [--wait 10m]` | trigger verification; `--wait` polls |
| `domain update NAME [--tls T] [--open-tracking=false] ...` | change tracking and TLS (PATCH) |
| `domain delete NAME` | remove it. Needs `--max-safety destructive` |
| `keys list` | key names, ids, last used (never the tokens) |
| `keys create --name N [--permission sending_access\|full_access] [--domain D] (--save FILE \| --show-token)` | the token is returned once; `--save` writes it to FILE at mode 600 and keeps it out of the output |
| `keys delete KEY_ID` | needs `--max-safety destructive` |
| `send --from F --to A[,B] --subject S (--text T \| --text-file F \| --html H \| --html-file F) [--cc] [--bcc] [--reply-to] [--idempotency-key K]` | send one email. Needs `--max-safety destructive`. Attachments, tags, templates and scheduling are not supported yet |
| `email get EMAIL_ID` | a sent email's status (`last_event`) |
| `webhooks list` | id, URL, events, status |
| `webhooks create --url U --events E,E (--save FILE \| --show-secret)` | the signing secret is shown once; `--save` keeps it out of the output |
| `webhooks update ID [--url] [--events] [--status enabled\|disabled]` | PATCH |
| `webhooks rotate-secret ID (--save FILE \| --show-secret)` | the old secret works for 24 more hours |
| `webhooks delete ID` | needs `--max-safety destructive` |

`NAME` is a domain name or a domain id. Every command takes `--dry-run` (reads still
happen; the write is only shown), `--account`, `--config`, `--pretty`. Output is JSON.
Resend allows 10 requests a second per team; a 429 is retried.

## What was and was not checked

Tested against a fake that follows Resend's published API (`go test ./...`).
Run against the real API: `check`, `domains`, `keys list`, `webhooks list`, and
`domain add` on a domain that already exists. `send --dry-run` was run to see the
request it would make. Not run against the real API: `domain add` for a new domain,
`verify`, `update`, `delete`, `keys create`, a real `send`, and everything under
`webhooks` that writes. The domain update call is a PATCH per Resend's OpenAPI file;
one docs page says POST. Event types are checked only for their shape
(`email.delivered`), not against Resend's list, so Resend rejects an unknown one.
