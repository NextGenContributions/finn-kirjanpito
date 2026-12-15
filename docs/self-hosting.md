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

	reverse_proxy 127.0.0.1:8080
}
```

With `.env` alongside `docker-compose.yml`:

```dotenv
DATA_DIR=/data
PORT=8080
BASE_URL=https://books.example.fi
COOKIE_SECURE=true
```

Then start or reload:

```bash
sudo systemctl reload caddy
docker compose up -d
curl -fsS https://books.example.fi/healthz
```

For update, rollback, and recovery procedures, continue to [docs/runbook.md](runbook.md).
