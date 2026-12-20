-- Personal tags must never be searchable by other household users.
-- Rebuild the shared catalog index without the legacy cross-user tags column,
-- keeping existing catalog terms, and move tags into a per-user index that
-- triggers keep in sync with user_books in the same transaction.

CREATE VIRTUAL TABLE works_fts_catalog USING fts5(
    work_id UNINDEXED,
    title,
    authors,
    series,
    isbns
);
INSERT INTO works_fts_catalog (work_id, title, authors, series, isbns)
SELECT work_id, title, authors, series, isbns FROM works_fts;
DROP TABLE works_fts;
ALTER TABLE works_fts_catalog RENAME TO works_fts;

CREATE VIRTUAL TABLE user_tags_fts USING fts5(
    user_id UNINDEXED,
    work_id UNINDEXED,
    tags
);

INSERT INTO user_tags_fts (user_id, work_id, tags)
SELECT ub.user_id, ub.work_id, (SELECT group_concat(je.value, ' ') FROM json_each(ub.tags_json) je)
FROM user_books ub
WHERE json_valid(ub.tags_json) AND json_type(ub.tags_json) = 'array' AND json_array_length(ub.tags_json) > 0;

CREATE TRIGGER user_books_tags_ai AFTER INSERT ON user_books
WHEN json_array_length(new.tags_json) > 0
BEGIN
    INSERT INTO user_tags_fts (user_id, work_id, tags)
    VALUES (new.user_id, new.work_id, (SELECT group_concat(je.value, ' ') FROM json_each(new.tags_json) je));
END;

CREATE TRIGGER user_books_tags_au AFTER UPDATE OF tags_json ON user_books
WHEN old.tags_json IS NOT new.tags_json
BEGIN
    DELETE FROM user_tags_fts WHERE user_id = old.user_id AND work_id = old.work_id;
    INSERT INTO user_tags_fts (user_id, work_id, tags)
    SELECT new.user_id, new.work_id, (SELECT group_concat(je.value, ' ') FROM json_each(new.tags_json) je)
    WHERE json_array_length(new.tags_json) > 0;
END;

CREATE TRIGGER user_books_tags_ad AFTER DELETE ON user_books
WHEN old.tags_json != '[]'
BEGIN
    DELETE FROM user_tags_fts WHERE user_id = old.user_id AND work_id = old.work_id;
END;
