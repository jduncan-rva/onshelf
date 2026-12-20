CREATE TABLE user_up_next (
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    work_id TEXT NOT NULL REFERENCES works(id) ON DELETE CASCADE,
    position INTEGER NOT NULL CHECK (position > 0),
    added_at INTEGER NOT NULL,
    PRIMARY KEY (user_id, work_id)
);
CREATE UNIQUE INDEX idx_user_up_next_user_pos ON user_up_next(user_id, position);
CREATE INDEX idx_user_up_next_work ON user_up_next(work_id);
