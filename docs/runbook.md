# Runbook — self-hosting finn-kirjanpito

## What you need

- A small Linux host (1 vCPU / 512 MB RAM is plenty) with Docker and Docker Compose, or a
  reverse proxy (Caddy, nginx, Traefik) in front for HTTPS.
- One directory for the data volume: the SQLite database, attachments and backups live there.

## Start

```bash
# docker-compose.yml
services:
  finn-kirjanpito:
    image: ghcr.io/nextgencontributions/finn-kirjanpito:latest
    restart: unless-stopped
    ports: ["8080:8080"]
    environment:
      DATA_DIR: /data
      COOKIE_SECURE: "true"   # if you serve over HTTPS (put it behind a TLS proxy)
      BASE_URL: "https://books.example.fi"
    volumes: ["./data:/data"]
```

```bash
docker compose up -d
docker compose logs -f        # wait for "listening on :8080"
curl -fsS http://localhost:8080/healthz
```

Open `http://localhost:8080` → the first-run wizard asks for the admin user and the company
details (name, business ID, VAT number, VAT registration, VAT period, financial year start,
bank account). Then work through the onboarding checklist on the dashboard.

Put it behind HTTPS before exposing it: the session cookie is only `Secure` when
`COOKIE_SECURE=true` and your proxy terminates TLS.

## Update (the routine security update)

```bash
docker compose pull
docker compose up -d
docker compose logs -f --tail 50
```

The image is rebuilt every Monday from updated dependencies; `latest` (and the dated
`v1.x.y` tag) carries the new version. Schema migrations run automatically at start.
Pin `v1.x.y` in compose if you want to decide when to upgrade.

## Backups

- The app writes a consistent copy of the database to `DATA_DIR/backups/` daily and keeps 14.
- Manual: **Settings → Backup** (admin) streams a zip with the database snapshot + all
  attachments.
- Off-host copy: add a cron/timer that rsyncs `DATA_DIR/backups` to another machine or object
  storage. A backup on the same disk is not a backup.

### Restore

```bash
docker compose stop
cp data/backups/finn-kirjanpito-YYYYMMDD-HHMMSS.db data/finn-kirjanpito.db
# attachments are under data/files/ — restore the whole data dir if you took a full backup
docker compose start
curl -fsS http://localhost:8080/healthz
```

Check after restore: dashboard cash balance, last invoice number, latest VAT period.

## Reset a password

```bash
docker compose exec finn-kirjanpito /finn-kirjanpito reset-password \
  --email you@example.fi        # password is read from stdin, never argv
```

or, outside Docker, the same subcommand on the binary with `DATA_DIR` pointing at the data
directory. It refuses to run if the email does not exist.

## Troubleshooting

| Symptom | Check |
|---|---|
| `permission denied` writing data | the container runs as non-root (uid 65532); `chown -R 65532:65532 ./data` |
| Login redirects in a loop | `COOKIE_SECURE=true` without HTTPS in front — set it to `false` for plain HTTP on localhost |
| `/healthz` fails on DB | disk full, or a stale `-wal`/`-shm`; stop, back up, inspect with `sqlite3 data/finn-kirjanpito.db "PRAGMA integrity_check;"` |
| "period is locked" when posting | that month's VAT return was marked filed, or the year was closed. Re-open the lock in Settings → Period locks, or post the correction in the next open period (KPL 2:5) |
| Version in the footer is wrong | the image was built without `--build-arg VERSION`; CI injects it from the `VERSION` file |
| Migrations fail on start | the binary is older than the database schema. Do not downgrade across migrations without restoring the pre-upgrade backup |

## Maintenance calendar (what the app reminds you about)

| When | Action |
|---|---|
| Monthly/quarterly by the 12th of the 2nd month | File + pay VAT in MyTax (OmaVero), then "Mark as filed" in the app (locks the period) |
| Within 5 days of payday | Report wages to the Incomes Register (payroll is out of scope for the app — see the help article) |
| 4 months after FY end | Approve statements, file form 6B + statements to the Tax Administration |
| 8 months after FY end | File statements to PRH (ytj.fi online service), free of charge |

The authoritative dates for the installed company are on the app's **Deadlines** page.
