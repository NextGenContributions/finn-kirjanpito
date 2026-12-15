# Attachments on disk behind an authenticated handler

## Context
Receipts and invoices must be kept 6 years and be verifiable; they may contain personal data.

## Decision
Files are stored under `DATA_DIR/files/<year>/<sha256>.<ext>`, max 10 MB, MIME allowlist
(pdf, jpg, jpeg, png). They are served only by `GET /files/{id}` after session auth (and
project-scoped via the voucher row). No public static path.

## Consequences
- Backups are a directory copy; dedupe by hash is free.
- The app is the only door to the documents.
