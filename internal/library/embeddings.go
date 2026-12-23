package library

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"strings"
	"unicode/utf8"
)

const (
	// MaxEmbeddingDims bounds accepted vector sizes (largest common models use 3072-4096).
	MaxEmbeddingDims = 8192
	// maxEmbeddingDescription caps the synopsis so the catalog text fits common 8k-token models.
	maxEmbeddingDescription = 6000
)

// ErrInvalidEmbedding reports an empty, oversized, non-finite, or zero-length vector.
var ErrInvalidEmbedding = errors.New("invalid embedding vector")

// EmbeddingJob is one work whose catalog-only text needs embedding under the
// current model. Text never contains personal reading state, ratings,
// reflections, impressions, or user tags.
type EmbeddingJob struct {
	WorkID      string
	Text        string
	ContentHash string
}

// NormalizeEmbedding validates a vector and returns an L2-normalized copy so
// cosine similarity is a plain dot product.
func NormalizeEmbedding(v []float32) ([]float32, error) {
	if len(v) == 0 || len(v) > MaxEmbeddingDims {
		return nil, fmt.Errorf("%w: %d dimensions (want 1-%d)", ErrInvalidEmbedding, len(v), MaxEmbeddingDims)
	}
	var sum float64
	for _, x := range v {
		f := float64(x)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, fmt.Errorf("%w: non-finite component", ErrInvalidEmbedding)
		}
		sum += f * f
	}
	norm := math.Sqrt(sum)
	if norm == 0 || math.IsInf(norm, 0) {
		return nil, fmt.Errorf("%w: zero or overflowing length", ErrInvalidEmbedding)
	}
	out := make([]float32, len(v))
	for i, x := range v {
		out[i] = float32(float64(x) / norm)
	}
	return out, nil
}

func encodeVector(v []float32) []byte {
	b := make([]byte, 4*len(v))
	for i, x := range v {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(x))
	}
	return b
}

func decodeVector(b []byte) []float32 {
	v := make([]float32, len(b)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}
	return v
}

// catalogTextColumns selects the shared catalog fields scanned by catalogFields.dest; keep them in sync.
const catalogTextColumns = `w.title, w.genres_json, w.index_tags_json, w.description,
	(SELECT json_group_array(name) FROM (SELECT a.name FROM work_authors wa
		JOIN authors a ON a.id = wa.author_id WHERE wa.work_id = w.id ORDER BY wa.position)),
	(SELECT json_group_array(name) FROM (SELECT se.name FROM work_series ws
		JOIN series se ON se.id = ws.series_id WHERE ws.work_id = w.id ORDER BY se.name))`

// catalogFields is a work's shared catalog text: never personal reading state,
// ratings, reflections, impressions, or user tags.
type catalogFields struct{ title, genres, tags, description, authors, series string }

func (c *catalogFields) dest() []any {
	return []any{&c.title, &c.genres, &c.tags, &c.description, &c.authors, &c.series}
}

// text renders the catalog fields embedded or reranked for a work, capping the
// description at maxDescription bytes.
func (c catalogFields) text(maxDescription int) string {
	var b strings.Builder
	line := func(label, value string) {
		if value = strings.Join(strings.Fields(value), " "); value != "" {
			b.WriteString(label + ": " + value + "\n")
		}
	}
	line("Title", c.title)
	line("Authors", strings.Join(decodeStringSlice(c.authors), ", "))
	line("Series", strings.Join(decodeStringSlice(c.series), ", "))
	line("Genres", strings.Join(decodeStringSlice(c.genres), ", "))
	line("Subjects", strings.Join(decodeStringSlice(c.tags), ", "))
	line("Description", truncateRunes(c.description, maxDescription))
	return strings.TrimSpace(b.String())
}

func truncateRunes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	s = s[:maxBytes]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

func contentHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// embeddingState is the stored row for a work, if any.
type embeddingState struct {
	modelID, hash string
	hasVector     bool
	nextAt        int64
}

// due reports whether a work with the given current hash needs embedding now.
func (st embeddingState) due(modelID, hash string, now int64) bool {
	switch {
	case st.modelID != modelID || st.hash != hash:
		return true // never embedded, new model, or changed catalog text
	case st.hasVector:
		return false
	default:
		return st.nextAt > 0 && st.nextAt <= now // failed: retry when backoff elapses; 0 means gave up
	}
}

// ListWorkEmbeddingJobs returns up to limit works (oldest first; limit <= 0
// means all) whose catalog text has no current embedding under modelID:
// never embedded, embedded with another model or older text, or failed with a
// due retry. Unchanged works and works in retry backoff are skipped.
func (s *Store) ListWorkEmbeddingJobs(ctx context.Context, modelID string, limit int) ([]EmbeddingJob, error) {
	now := s.now().UnixMilli()
	var jobs []EmbeddingJob
	err := s.eachRow(ctx, `
		SELECT w.id, `+catalogTextColumns+`,
			COALESCE(e.model_id, ''), COALESCE(e.content_hash, ''), e.vector IS NOT NULL, COALESCE(e.next_at, 0)
		FROM works w
		LEFT JOIN work_embeddings e ON e.work_id = w.id
		ORDER BY w.created_at ASC, w.id ASC
	`, nil, func(r *sql.Rows) error {
		if limit > 0 && len(jobs) >= limit {
			return nil
		}
		var id string
		var c catalogFields
		var st embeddingState
		if err := r.Scan(append([]any{&id}, append(c.dest(), &st.modelID, &st.hash, &st.hasVector, &st.nextAt)...)...); err != nil {
			return err
		}
		if strings.TrimSpace(c.title) == "" || isISBNPlaceholderTitle(c.title) {
			return nil // placeholder works are embedded once enrichment gives them a title
		}
		text := c.text(maxEmbeddingDescription)
		if hash := contentHash(text); st.due(modelID, hash, now) {
			jobs = append(jobs, EmbeddingJob{WorkID: id, Text: text, ContentHash: hash})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list work embedding jobs: %w", err)
	}
	return jobs, nil
}

// SaveWorkEmbeddings stores one normalized vector per job under modelID.
// Works deleted since the job was listed are skipped.
func (s *Store) SaveWorkEmbeddings(ctx context.Context, modelID string, jobs []EmbeddingJob, vectors [][]float32) error {
	if len(jobs) != len(vectors) {
		return fmt.Errorf("save work embeddings: %d jobs but %d vectors", len(jobs), len(vectors))
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := s.now().UnixMilli()
	for i, job := range jobs {
		v, err := NormalizeEmbedding(vectors[i])
		if err != nil {
			return fmt.Errorf("save work embedding %s: %w", job.WorkID, err)
		}
		if err := upsertEmbeddingTx(ctx, tx, job, modelID, len(v), encodeVector(v), "", 0, 0, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// FailWorkEmbeddings records a redacted failure for each job and schedules the
// shared bounded exponential retry backoff (failureBackoff); after the last
// delay the work is given up until its catalog text, the model, or a backfill resets it.
func (s *Store) FailWorkEmbeddings(ctx context.Context, modelID string, jobs []EmbeddingJob, msg string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := s.now()
	for _, job := range jobs {
		var attempts int
		err := tx.QueryRowContext(ctx, `
			SELECT attempts FROM work_embeddings
			WHERE work_id = ? AND model_id = ? AND content_hash = ? AND vector IS NULL
		`, job.WorkID, modelID, job.ContentHash).Scan(&attempts)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("load work embedding attempts for %s: %w", job.WorkID, err)
		}
		attempts++
		var next int64
		if attempts <= len(failureBackoff) {
			next = now.Add(failureBackoff[attempts-1]).UnixMilli()
		} else {
			log.Printf("embedding indexer: giving up on work %s after %d failed attempts: %s", job.WorkID, attempts, msg)
		}
		if err := upsertEmbeddingTx(ctx, tx, job, modelID, 0, nil, msg, attempts, next, now.UnixMilli()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func upsertEmbeddingTx(ctx context.Context, tx *sql.Tx, job EmbeddingJob, modelID string, dims int, vector []byte, msg string, attempts int, next, now int64) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO work_embeddings (work_id, model_id, content_hash, dims, vector, error, attempts, next_at, updated_at)
		SELECT id, ?, ?, ?, ?, ?, ?, ?, ? FROM works WHERE id = ?
		ON CONFLICT(work_id) DO UPDATE SET
			model_id = excluded.model_id, content_hash = excluded.content_hash, dims = excluded.dims,
			vector = excluded.vector, error = excluded.error, attempts = excluded.attempts,
			next_at = excluded.next_at, updated_at = excluded.updated_at
	`, modelID, job.ContentHash, dims, vector, msg, attempts, next, now, job.WorkID)
	if err != nil {
		return fmt.Errorf("store work embedding %s: %w", job.WorkID, err)
	}
	return nil
}

// ResetWorkEmbeddingFailures clears every recorded embedding failure (including
// given-up works) so the indexer retries them immediately; it returns how many were reset.
func (s *Store) ResetWorkEmbeddingFailures(ctx context.Context) (int, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM work_embeddings WHERE vector IS NULL`)
	if err != nil {
		return 0, fmt.Errorf("reset work embedding failures: %w", err)
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// WorkEmbeddings loads the stored L2-normalized vectors for the given works
// under modelID. Works without a current-model vector are absent from the map;
// a vector may lag the latest catalog text until the indexer re-embeds it.
func (s *Store) WorkEmbeddings(ctx context.Context, modelID string, workIDs []string) (map[string][]float32, error) {
	out := make(map[string][]float32, len(workIDs))
	if len(workIDs) == 0 || modelID == "" {
		return out, nil
	}
	ids, err := json.Marshal(workIDs)
	if err != nil {
		return nil, err
	}
	err = s.eachRow(ctx, `
		SELECT e.work_id, e.vector FROM work_embeddings e
		WHERE e.model_id = ? AND e.vector IS NOT NULL
		  AND e.work_id IN (SELECT value FROM json_each(?))
	`, []any{modelID, string(ids)}, func(r *sql.Rows) error {
		var id string
		var blob []byte
		if err := r.Scan(&id, &blob); err != nil {
			return err
		}
		out[id] = decodeVector(blob)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("load work embeddings: %w", err)
	}
	return out, nil
}
