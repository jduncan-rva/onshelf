---
name: onshelf-domain-api
description: Add or modify OnShelf library domain logic, REST endpoints (/api/v1/), OpenAPI 3.1 spec, MCP tools (/api/v1/mcp), or CLI commands (cmd/onshelf/). Use whenever changing internal/library/, internal/api/, or cmd/onshelf/.
---

# OnShelf Domain, REST API, MCP & CLI

## 4-Layer Book Model

1. **`works`** — Logical book (`authors`, `series` with decimal `position`, cover, `metadata_overrides_json`, enrichment status).
2. **`editions`** — Specific manifestation (`isbn10`, `isbn13`, `asin`, format, publisher, pages, duration) with partial unique identifier indexes.
3. **`copies`** — Household physical inventory (`format`, `quantity`, `owner_user_id`, `lent_to`, `notes`, `acquired_at`).
4. **`user_books` + `read_runs`** — Per-user reading status (`none`/`tbr`/`reading`/`read`/`dnf`), quarter-star ratings (`0.25–5.0`), reflection, impression, tags, and timestamped read history (`manual`/`storygraph`/`audiobookshelf`).

## Non-Negotiable Invariants

- **Household vs. personal privacy:** `works`, `editions`, `series`, and `copies` are shared across the household. `user_books` and `read_runs` belong strictly to each user. Surface other household members' activity only as compact read/unread summaries in `CheckBook` (never reflections, ratings, impressions, or run details; omitted from MCP `get_work`). MCP tools always act as the API key's owner and never accept a `user_id` parameter.
- **Work-level bookstore verdict:** `CheckBook` normalizes ISBN-10/13, resolves edition mismatches at the Work level (via local editions, upstream lookup, or `works_fts`), and returns plain verdict headlines with no dangling separators.
- **One implementation & contract parity:** REST handlers (`internal/api/*.go`), MCP tools (`internal/api/mcp_tools.go`), and CLI subcommands (`cmd/onshelf/`) share `internal/library` and `internal/auth`—never duplicate normalization or lookup logic. Update `internal/api/openapi.yaml` and MCP tool schemas in the same change as any route or payload edit. Fail loudly on invalid input, unknown users, or store errors; never swallow errors or silently degrade responses.
- **Auth boundaries:** REST accepts session cookies or `Authorization: Bearer onshelf_...`. `POST /api/v1/mcp` is stateless Streamable HTTP and accepts **Bearer API keys only**—reject session cookies (`401`), reject cross-origin `Origin`/`Sec-Fetch-Site` (`403`), cap bodies at 2 MiB, and return `405` on `GET`/`DELETE` after auth.

## Verify

```sh
make test-go
```

Personal impression: nullable structured object with summary (≤140 characters), up to three unique StoryGraph moods, pace (slow/medium/fast/null), up to three unique worked and dragged facets each (writing, characters, plot, pacing, atmosphere, ending, ideas, narration; disjoint), dnf_reason (wrong_time, pacing, writing, characters, narration, lost_interest, content, or null; non-null only for DNF), and keep (reread, one_and_done, unhaul, or null; reread invalid for DNF). Manual writes lock the impression; legacy overflow is read-only. REST and MCP reject the old review/private_notes/moods/pace fields; use reflection and impression.

Personal impression: nullable structured object with summary (≤140 characters), up to three unique StoryGraph moods, pace (slow/medium/fast/null), up to three unique worked and dragged facets each (writing, characters, plot, pacing, atmosphere, ending, ideas, narration; disjoint), dnf_reason (wrong_time, pacing, writing, characters, narration, lost_interest, content, or null; non-null only for DNF), and keep (reread, one_and_done, unhaul, or null; reread invalid for DNF). Manual writes lock the impression; legacy overflow is read-only. REST and MCP reject the old review/private_notes/moods/pace fields; use reflection and impression.
