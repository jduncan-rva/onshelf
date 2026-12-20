# OnShelf — UX Laws & Design Standards

OnShelf is built for **households and avid readers** tracking physical books they own and the books they read.

## Core Laws

1. **Bookstore Verdict in `<100ms`:** Searching or scanning an ISBN immediately answers *"Do we own a copy, where is it, and have I read it?"* before showing secondary metadata. Edition mismatches (paperback scan vs. owned hardcover) are resolved at the Work level.
2. **Covers Lead, Chrome Recedes:** Book covers carry the visual richness. Navigation, sidebars, and cards use quiet Rag Paper / Midnight Cloth neutrals so covers and ownership verdicts stand out cleanly.
3. **Zero Gamification, Full Reading History:** No streaks, badges, XP, leaderboards, or social feeds. Keep the essentials avid readers value: quarter-star ratings (`0.25–5.0`), reviews, personal notes, tags, series gap detection, and honest time-series reading charts.
4. **Shared Shelf, Personal Reading State:** Physical `copies` (format, quantity, lent-to) and catalog `works`/`editions`/`series`/`genres` belong to the household. Status (`tbr`/`reading`/`read`/`dnf`), ratings, private notes, personal `tags`, and `read_runs` belong to each individual user.
5. **Single-Step Capture & Safe Reversibility:** Adding a book, marking a copy owned, changing reading status, or logging a read run takes one clear action with immediate feedback. Destructive deletes confirm cleanly.
6. **Idempotent Imports & Manual Overrides:** Re-importing a StoryGraph CSV never duplicates books, physical copies, or read runs. Every auto-enriched metadata field can be manually edited and locked against future overwrites.
7. **Agent & API Parity:** Core workflows are exposed cleanly via JSON REST + OpenAPI 3.1 and the `onshelf` CLI so AI agents (Sadie, Claude, Gemini CLI) are first-class citizens alongside the Web UI.
8. **Accessible Dual-Theme Design:** Support both **Rag Paper (Light)** and **Midnight Cloth (Dark)** with WCAG AA contrast, full keyboard navigation, and comfortable touch targets (`>=44px`).
