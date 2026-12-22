ALTER TABLE user_books ADD COLUMN reflection TEXT NOT NULL DEFAULT '';
ALTER TABLE user_books ADD COLUMN impression_json TEXT;
ALTER TABLE user_books ADD COLUMN impression_locked INTEGER NOT NULL DEFAULT 0;
ALTER TABLE user_books ADD COLUMN impression_overflow_json TEXT;

UPDATE user_books SET reflection = CASE
    WHEN review = '' THEN private_notes
    WHEN private_notes = '' OR review = private_notes THEN review
    ELSE review || char(10,10) || private_notes END;

WITH tokens AS (
    SELECT b.user_id, b.work_id, j.key AS pos,
        trim(j.value, char(9,10,11,12,13,32)) AS raw,
        lower(trim(j.value, char(9,10,11,12,13,32))) AS mood
    FROM user_books b, json_each(b.moods_json) j
), unique_tokens AS (
    SELECT *, row_number() OVER (PARTITION BY user_id, work_id, mood ORDER BY pos) AS duplicate
    FROM tokens WHERE mood <> ''
), classified AS (
    SELECT *, mood IN ('adventurous','emotional','dark','funny','hopeful','informative','inspiring','lighthearted','mysterious','reflective','relaxing','sad','tense','challenging') AS canonical
    FROM unique_tokens WHERE duplicate = 1
), ranked AS (
    SELECT *, sum(canonical) OVER (PARTITION BY user_id, work_id ORDER BY pos) AS rank
    FROM classified
)
UPDATE user_books AS b SET
    impression_json = json_object(
        'summary','', 'moods', json((SELECT json_group_array(mood ORDER BY pos) FROM ranked r WHERE r.user_id=b.user_id AND r.work_id=b.work_id AND canonical AND rank<=3)),
        'pace', CASE WHEN lower(trim(pace,char(9,10,11,12,13,32))) IN ('slow','medium','fast') THEN lower(trim(pace,char(9,10,11,12,13,32))) END,
        'worked',json('[]'), 'dragged',json('[]'), 'dnf_reason',NULL,'keep',NULL),
    impression_overflow_json = json_object(
        'moods',json((SELECT json_group_array(raw ORDER BY pos) FROM ranked r WHERE r.user_id=b.user_id AND r.work_id=b.work_id AND (NOT canonical OR rank>3))),
        'pace', CASE WHEN lower(trim(pace,char(9,10,11,12,13,32))) IN ('slow','medium','fast') THEN NULL ELSE nullif(trim(pace,char(9,10,11,12,13,32)),'') END);

UPDATE user_books SET impression_overflow_json=NULL
WHERE json_array_length(impression_overflow_json,'$.moods')=0 AND json_extract(impression_overflow_json,'$.pace') IS NULL;
UPDATE user_books SET impression_json=NULL
WHERE impression_overflow_json IS NULL AND json_array_length(impression_json,'$.moods')=0 AND json_extract(impression_json,'$.pace') IS NULL;
UPDATE user_books SET impression_locked=1 WHERE impression_json IS NOT NULL;

ALTER TABLE user_books DROP COLUMN review;
ALTER TABLE user_books DROP COLUMN private_notes;
ALTER TABLE user_books DROP COLUMN moods_json;
ALTER TABLE user_books DROP COLUMN pace;

-- Status can also change through read runs and Audiobookshelf updates.
CREATE TRIGGER user_books_impression_status AFTER UPDATE OF status ON user_books
WHEN NEW.impression_json IS NOT NULL AND NEW.status <> OLD.status
BEGIN
    UPDATE user_books SET impression_json=json_set(NEW.impression_json,
        '$.dnf_reason', CASE WHEN NEW.status='dnf' THEN json_extract(NEW.impression_json,'$.dnf_reason') END,
        '$.keep', CASE WHEN NEW.status='dnf' AND json_extract(NEW.impression_json,'$.keep')='reread' THEN NULL ELSE json_extract(NEW.impression_json,'$.keep') END)
    WHERE user_id=NEW.user_id AND work_id=NEW.work_id;
END;
