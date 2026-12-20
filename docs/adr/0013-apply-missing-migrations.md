# 0013: Apply migrations older than the newest applied one

**Status:** Accepted
**Date:** 2026-12-08

## Context

Every Anvil binary shares one database (ADR 0001), and the user runs builds from feature branches against it next to the installed one. A branch build applies its own migrations, so the database can hold a migration newer than one `main` adds later, or than one another branch carries. By default goose then refuses to start with "missing migrations", and the only way out is editing `goose_db_version` by hand. The chief and leads migration (`20261207120000_add_chief_and_leads.sql`) is one such case.

## Decision

Both `goose.Up` calls in `internal/db/connect.go` pass `goose.WithAllowMissing()`, so a migration that wasn't applied runs even when a newer one already has. In return, every migration stays additive and idempotent: it creates tables, columns and indexes with `IF NOT EXISTS` (or an equivalent guard), and never assumes which other migrations have or haven't run.

## Alternatives

- **Refuse to start, goose's default.** Safe for the schema, but any branch build can lock every other binary out of the database.
- **Renumber a migration when its branch merges.** Databases a branch build already migrated keep the old version, so they'd apply it twice.
- **A database per branch build.** Splits sessions and OAuth tokens across databases, which ADR 0001 exists to avoid.

## Consequences

- Migrations can run out of order, so one that drops, renames or rebuilds a table needs its own design and can't rely on this ADR.
- A migration that isn't idempotent can fail at startup on a database another binary already changed; `internal/db/connect_test.go` covers the out-of-order case for the chief and leads migration.
- SQLite has no `ADD COLUMN IF NOT EXISTS`, so a column is guarded instead by goose's version row, read under `<db>.migrate.lock`, which opening a database holds from its first touch (`migrationLock`, `internal/db/connect.go`, added 2026-12-17). goose takes no lock of its own, and two processes opening a database at once (windows re-execing onto a new build) would otherwise both apply the same migration. A column migration must add only columns no other migration adds.
- A migration edited after any build applied it never reaches that database, since goose skips a recorded version; on 2026-12-20 a hosts-branch build had applied `20261218130000_add_restart_carry.sql` before the branch added three columns to it, and a restart drain on that database lost every running lead. So opening a database, and a host before it drains for a restart, compares it with one migrated fresh from the embedded files and adds missing tables and columns (`db.RepairSchema`); it never drops or rebuilds anything, and skips indexes. CI fails a pull request that edits or deletes a migration already on `main` (`scripts/check_migrations_append_only.sh`).
