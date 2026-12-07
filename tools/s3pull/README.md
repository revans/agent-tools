# s3pull

Bulk-download (or stream into one .zip) everything under an S3 prefix.

    s3pull -bucket my-bucket -prefix amazon/2026/ -ext csv,json -out ./data
    s3pull -bucket my-bucket -prefix walmart/ -zip walmart.zip
    s3pull -bucket my-bucket -prefix ebay/ -dry-run     # count + size only
    s3pull -bucket my-bucket -prefix amazon/ -find invoices

## Credentials

Run `s3pull init` once. It adds an `[s3pull]` table to the shared
`~/.config/agent-tools/config.toml` (mode 0600; see [docs/configuration.md](../../docs/configuration.md)):

```toml
[s3pull]
default = "gierd"

[s3pull.accounts.gierd]
access_key_id_env     = "GIERD_AWS_ACCESS_KEY_ID"
secret_access_key_env = "GIERD_AWS_SECRET_ACCESS_KEY"
region_env            = "GIERD_AWS_REGION"
# session_token_env   = "GIERD_AWS_SESSION_TOKEN"
# bucket = "my-bucket"
```

Set `GIERD_AWS_ACCESS_KEY_ID`, `GIERD_AWS_SECRET_ACCESS_KEY` and `GIERD_AWS_REGION` in the environment. Each field can
instead be written as the value itself or as `NAME_command` (a command that prints it). The MCP
server needs the variables in its own environment, so a `_command` is safer there.
`-account NAME` picks another account; `-config FILE` or `$S3PULL_CONFIG` picks another file.

`-creds FILE` still works and skips the config: `AWS_ACCESS_KEY_ID=...`, `AWS_SECRET_ACCESS_KEY=...`,
optional `AWS_SESSION_TOKEN`, `AWS_REGION`, `bucket=`, or an AWS-style INI file (`-profile NAME`).

## Behavior

Resumable: rerun the same command; files whose local size matches are skipped. Failures are listed in
`s3pull-failures.tsv`. Region is auto-detected. S3 cannot zip server-side, so `-zip` compresses as it downloads.
