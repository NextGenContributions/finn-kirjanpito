# Go, SQLite and server-rendered HTML

## Context
A small company on a tight budget must self-host their bookkeeping. The host is a small VPS or
a home server; nobody wants a build toolchain or a Node stack to maintain.

## Decision
One Go binary. SQLite for storage. Server-rendered `html/template` pages, one CSS file, one
small vanilla JS file — all embedded with `embed.FS`.

## Consequences
- `docker run` with one volume is the whole deployment; backups are one file plus attachments.
- No SPA; interactions are form submits with small JS enhancements. Acceptable for a
  bookkeeping UI.
- Search/analytics over the data is simple SQL.
