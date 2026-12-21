CREATE TABLE household_search_links (
    position INTEGER PRIMARY KEY CHECK (position >= 1 AND position <= 5),
    label TEXT NOT NULL CHECK (length(trim(label)) > 0),
    url_template TEXT NOT NULL CHECK (length(trim(url_template)) > 0),
    updated_at INTEGER NOT NULL
);
