CREATE TABLE reading_goals (
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    year TEXT NOT NULL CHECK (year GLOB '[0-9][0-9][0-9][0-9]'),
    books INTEGER CHECK (books IS NULL OR books > 0),
    pages INTEGER CHECK (pages IS NULL OR pages > 0),
    listening_hours INTEGER CHECK (listening_hours IS NULL OR listening_hours > 0),
    updated_at INTEGER NOT NULL,
    PRIMARY KEY (user_id, year)
);
