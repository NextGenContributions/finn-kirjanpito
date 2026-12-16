# Self-hosting and HTTPS

`finn-kirjanpito` is designed to run on a single small Linux host (1 vCPU / 512 MB RAM is ample) behind a TLS-terminating reverse proxy. For day-to-day operations—starting, updating, backups, restores, password resets, and troubleshooting—see the [Runbook](runbook.md).

## Checklist before exposing to the internet

1. **Data directory ownership**: The container runs as non-root (`uid 65532`, `gid 65532`). Ensure the host volume directory is owned by `65532:65532`:
   ```bash
   mkdir -p ./data
   sudo chown -R 65532:65532 ./data
   ```
2. **Bind Docker to localhost behind your proxy**: When your reverse proxy runs on the same host, bind port `8080` to `127.0.0.1` in `docker-compose.yml` (`"127.0.0.1:8080:8080"`) or block external `8080` traffic in your firewall so clients cannot bypass HTTPS.
3. **Enable secure cookies**: Set `COOKIE_SECURE=true` and `BASE_URL=https://books.example.fi` (your domain) in `.env` or `docker-compose.yml`. Session cookies are marked `Secure` only when `COOKIE_SECURE=true`.
4. **Off-host backups**: The app writes daily SQLite snapshots to `DATA_DIR/backups/` (keeping 14), and admins can download a full `.zip` (database + attachments) under **Settings → Backup**. Sync `./data/backups/` and `./data/files/` off-host (e.g., `rsync`, `restic`, or `rclone` on a systemd timer). See [Runbook — Backups & Restore](runbook.md#backups).
5. **Protect credential encryption**: By default, the app generates `DATA_DIR/secret.key` for LLM and search-provider credentials. This key is intentionally excluded from downloaded ZIP backups. Back it up separately in a secret manager, or set `SETTINGS_ENCRYPTION_KEY` to a protected 32-byte hex/base64 secret. Restoring data without its matching key leaves saved credentials unreadable; re-enter them under **Settings → Assistant**.
6. **Enable the optional assistant carefully**: Configure the provider, model and web-search options as an administrator under **Settings → Assistant**. The assistant sends chat content and explicitly attached files to the selected LLM; configure a provider whose privacy terms meet your requirements. Create scoped bearer tokens under **Settings → API Tokens** only for MCP clients that need them.

## TLS reverse proxy example (Caddy)

[Caddy](https://caddyserver.com/) provisions and renews Let's Encrypt certificates automatically.

`/etc/caddy/Caddyfile`:

```caddyfile
books.example.fi {
	encode zstd gzip

	# Receipt uploads are capped at 10 MB per file; allow headroom for multipart forms.
	request_body {
		max_size 16MB
	}

	reverse_proxy 127.0.0.1:8080 {
		# Flush SSE chat events immediately instead of buffering them.
		flush_interval -1
	}
}
```

With `.env` alongside `docker-compose.yml`:

```dotenv
DATA_DIR=/data
PORT=8080
BASE_URL=https://books.example.fi
COOKIE_SECURE=true
# Optional: set this instead of relying on DATA_DIR/secret.key.
# Use 64 hex characters or standard base64 encoding of exactly 32 random bytes.
SETTINGS_ENCRYPTION_KEY=
```

Then start or reload:

```bash
sudo systemctl reload caddy
docker compose up -d
curl -fsS https://books.example.fi/healthz
```

For update, rollback, and recovery procedures, continue to [docs/runbook.md](runbook.md).

### SSE proxy buffering

The assistant streams events over Server-Sent Events. Disable response buffering and allow long
reads at the reverse proxy. For nginx, use these directives in the application location:

```nginx
proxy_buffering off;
proxy_read_timeout 240s;
proxy_send_timeout 240s;
```

The application returns `X-Accel-Buffering: no`; retain it or configure buffering off explicitly
if another proxy layer sits in front.

### Backup scope

The downloadable ZIP includes the SQLite snapshot, `data/files/`, `data/memory/`, and
`data/agent_files/`. It excludes `data/secret.key` by design. Keep a separate encrypted copy of
that key to preserve provider credentials across restore. If it is lost, the app remains usable,
but each encrypted provider key must be entered again.
