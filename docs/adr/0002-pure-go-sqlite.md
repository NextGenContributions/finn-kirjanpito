# Pure-Go SQLite (modernc.org/sqlite)

## Context
SQLite is the right store. Two drivers exist: a CGO one (mattn) and a pure-Go transpile
(modernc.org/sqlite).

## Decision
Use `modernc.org/sqlite` with `CGO_ENABLED=0`.

## Consequences
- Static binary, trivial cross-compilation, distroless image, no libc surprises.
- Slightly larger binary and slower queries than the C driver; irrelevant at this scale.
