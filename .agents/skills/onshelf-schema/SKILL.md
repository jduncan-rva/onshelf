---
name: onshelf-schema
description: Change OnShelf's SQLite schema, migrations, indexes, or FTS5 virtual tables in internal/db/ or database queries across internal/. Use whenever adding or editing internal/db/migrations/*.sql or SQL queries.
---

# OnShelf SQLite Schema & Migrations

OnShelf uses pure-Go `modernc.org/sqlite` (`CGO_ENABLED=0`) configured in `internal/db/db.go` with WAL mode, `SetMaxOpenConns(1)`, and `PRAGMA foreign_keys = ON`. `db.Open(":memory:")` is explicitly rejected—always use file-backed databases.

## Rules

1. **Append-only sequential migrations:** Migrations live in `internal/db/migrations/00N_<description>.sql` (embedded via `//go:embed migrations/*.sql`, applied in lexical order and recorded in `schema_migrations`). Never edit an already-shipped migration file. Check existing filenames before choosing the next number so parallel changes do not collide on a numeric prefix.
2. **Safe schema upgrades & foreign keys:** `applyMigration` disables `PRAGMA foreign_keys` around each script and re-enables it afterward. Any column drop or table rebuild must preserve existing user/library data and leave zero foreign-key violations (`PRAGMA foreign_key_check` clean). Test upgrading from prior schema states.
3. **IDs and timestamps:** Generate IDs with `db.NewID()`. Store internal timestamps (`created_at`, `updated_at`, `expires_at`, `last_used_at`) as integer Unix milliseconds (`time.Now().UnixMilli()`). Keep user-facing reading/acquisition dates (`started_at`, `finished_at`, `date_added`, `acquired_at`) as `YYYY-MM-DD` strings.
4. **FTS5 consistency:** Keep `works_fts` synchronized whenever works, authors, series, editions, or tags change, and always sanitize user search input through `db.FTSQuery(raw)` before `MATCH`.
5. **Test fixtures:** Give each isolated top-level `Test*` function `t.Parallel()`, its own `t.TempDir()` file-backed SQLite DB, and `t.Cleanup` teardown order.

## Verify

```sh
make test-go
```
