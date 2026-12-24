-- Per-link display options for household external search links. Existing rows
-- default to 0 (false), so pre-existing links keep their current behavior.
ALTER TABLE household_search_links ADD COLUMN copy_isbn INTEGER NOT NULL DEFAULT 0 CHECK (copy_isbn IN (0, 1));
ALTER TABLE household_search_links ADD COLUMN owned_only INTEGER NOT NULL DEFAULT 0 CHECK (owned_only IN (0, 1));
