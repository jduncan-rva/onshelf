package db

import (
	"context"
	"testing"
)

func TestMigration029WorkEmbeddingRevision(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path, raw := openMigratedBefore(t, ctx, "029")
	if _, err := raw.Exec(`
		INSERT INTO works(id,title,sort_title,normalized_key,created_at,updated_at)
		VALUES ('w','Book','book','book',1,1), ('other','Other','other','other',1,1);
		INSERT INTO authors(id,name,normalized_name,created_at) VALUES ('a','Author','author',1);
		INSERT INTO series(id,name,normalized_name,created_at) VALUES ('s','Series','series',1);
		INSERT INTO work_embeddings(work_id,model_id,content_hash,dims,vector,updated_at)
		VALUES ('w','model','hash',1,X'0000803F',1);
	`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	conn, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if n := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM work_embeddings
		WHERE work_id = 'w' AND embedding_rev = 0 AND content_hash = 'hash' AND vector = X'0000803F'`); n != 1 {
		t.Fatalf("preserved legacy embeddings = %d, want 1", n)
	}
	rev := func(id string) int {
		t.Helper()
		return queryScalarInt(t, ctx, conn, `SELECT embedding_rev FROM works WHERE id = ?`, id)
	}
	if got := rev("w"); got != 1 {
		t.Fatalf("upgraded work revision = %d, want 1", got)
	}
	for _, step := range []struct {
		sql         string
		work, other int
	}{
		{`UPDATE works SET updated_at = 2, title = title WHERE id = 'w'`, 0, 0},
		{`UPDATE works SET title = 'Revised' WHERE id = 'w'`, 1, 0},
		{`UPDATE works SET description = 'Synopsis' WHERE id = 'w'`, 1, 0},
		{`UPDATE works SET genres_json = '["Fantasy"]' WHERE id = 'w'`, 1, 0},
		{`UPDATE works SET index_tags_json = '["Adventure"]' WHERE id = 'w'`, 1, 0},
		{`INSERT INTO work_authors(work_id,author_id) VALUES ('w','a')`, 1, 0},
		{`UPDATE work_authors SET position = 2 WHERE work_id = 'w'`, 1, 0},
		{`UPDATE authors SET name = 'Renamed' WHERE id = 'a'`, 1, 0},
		{`UPDATE work_authors SET work_id = 'other' WHERE work_id = 'w'`, 1, 1},
		{`DELETE FROM authors WHERE id = 'a'`, 0, 1},
		{`INSERT INTO work_series(work_id,series_id) VALUES ('w','s')`, 1, 0},
		{`UPDATE series SET name = 'Renamed' WHERE id = 's'`, 1, 0},
		{`UPDATE work_series SET work_id = 'other' WHERE work_id = 'w'`, 1, 1},
		{`DELETE FROM series WHERE id = 's'`, 0, 1},
	} {
		before, beforeOther := rev("w"), rev("other")
		if _, err := conn.Exec(step.sql); err != nil {
			t.Fatalf("%s: %v", step.sql, err)
		}
		if d, other := rev("w")-before, rev("other")-beforeOther; d != step.work || other != step.other {
			t.Fatalf("%s: revision deltas = (%d, %d), want (%d, %d)", step.sql, d, other, step.work, step.other)
		}
	}
	if n := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM pragma_foreign_key_check`); n != 0 {
		t.Fatalf("foreign key violations = %d", n)
	}
}
