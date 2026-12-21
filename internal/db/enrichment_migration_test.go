package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestMigration008EnrichmentGeneration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "pre008.db")
	raw, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = raw.Close() })
	if _, err := raw.Exec("CREATE TABLE schema_migrations(name TEXT PRIMARY KEY, applied_at INTEGER NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	entries, err := migrationsFS.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() >= "008" {
			break
		}
		script, err := migrationsFS.ReadFile("migrations/" + entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		if err := applyMigration(ctx, raw, entry.Name(), script); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := raw.Exec(`INSERT INTO works(id,title,sort_title,normalized_key,description,enrichment_status,enrichment_error,created_at,updated_at)
 VALUES ('p','Pending','pending','p','keep','pending','',1,2),
 ('f','Failed','failed','f','keep','failed','lookup failed',1,2),
 ('c','Complete','complete','c','keep','complete','',1,2)`); err != nil {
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
	if n := queryScalarInt(t, ctx, conn, `SELECT COUNT(*) FROM works WHERE description='keep' AND enrichment_generation=0 AND updated_at=2 AND
 ((id='p' AND enrichment_status='pending') OR (id='c' AND enrichment_status='complete') OR (id='f' AND enrichment_status='failed' AND enrichment_error='lookup failed'))`); n != 3 {
		t.Fatalf("preserved works=%d", n)
	}
}
