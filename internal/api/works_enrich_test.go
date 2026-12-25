package api

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/metadata"
)

type enrichWorkState struct {
	status     string
	errMsg     string
	attempts   int
	revisits   int
	nextAt     int64
	generation int64
}

type enrichWorkFixture struct {
	t        *testing.T
	conn     *sql.DB
	lib      *library.Store
	enricher *metadata.Enricher
	srv      *Server
	cookie   *http.Cookie
	userID   string

	mu       sync.Mutex
	isbnHits map[string]int
	gates    map[string]*isbnGate
}

type isbnGate struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func newISBNGate() *isbnGate {
	return &isbnGate{
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
}

func (g *isbnGate) enter(ctx <-chan struct{}) {
	g.once.Do(func() { close(g.entered) })
	select {
	case <-g.release:
	case <-ctx:
	}
}

func (g *isbnGate) close() {
	select {
	case <-g.release:
	default:
		close(g.release)
	}
}

func newEnrichWorkFixture(t *testing.T) *enrichWorkFixture {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	f := &enrichWorkFixture{
		t:        t,
		conn:     conn,
		isbnHits: make(map[string]int),
		gates:    make(map[string]*isbnGate),
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/isbn/") {
			f.mu.Lock()
			f.isbnHits[r.URL.Path]++
			gate := f.gates[r.URL.Path]
			f.mu.Unlock()
			if gate != nil {
				gate.enter(r.Context().Done())
			}
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"totalItems":0}`))
	}))
	t.Cleanup(upstream.Close)

	f.lib = library.NewStore(conn, filepath.Join(dir, "covers"))
	resolver := metadata.NewResolver(metadata.Config{
		OpenLibraryBase: upstream.URL,
		GoogleBooksBase: upstream.URL,
		HTTPClient:      upstream.Client(),
	})
	f.enricher = metadata.NewEnricher(f.lib, resolver)
	f.srv = NewServer(Config{
		Auth:     auth.NewStore(conn),
		Library:  f.lib,
		Resolver: resolver,
		Enricher: f.enricher,
	})

	setupReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/setup", strings.NewReader(`{"email":"alex@example.test","display_name":"Alex Reader","password":"password123"}`))
	setupReq.Header.Set("Content-Type", "application/json")
	setupRec := httptest.NewRecorder()
	f.srv.ServeHTTP(setupRec, setupReq)
	if setupRec.Code != http.StatusCreated {
		t.Fatalf("setup = %d: %s", setupRec.Code, setupRec.Body.String())
	}
	f.cookie = setupRec.Result().Cookies()[0]
	var payload struct {
		User struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	if err := json.Unmarshal(setupRec.Body.Bytes(), &payload); err != nil || payload.User.ID == "" {
		t.Fatalf("decode setup user: %s (%v)", setupRec.Body.String(), err)
	}
	f.userID = payload.User.ID
	return f
}

func (f *enrichWorkFixture) startEnricher() {
	f.enricher.Start()
	f.t.Cleanup(f.enricher.Stop)
}

func (f *enrichWorkFixture) postEnrich(workID string, cookie *http.Cookie) *httptest.ResponseRecorder {
	f.t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/works/"+workID+"/enrich", nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	f.srv.ServeHTTP(rec, req)
	return rec
}

func (f *enrichWorkFixture) setGate(isbn string) *isbnGate {
	path := "/isbn/" + isbn + ".json"
	gate := newISBNGate()
	f.mu.Lock()
	f.gates[path] = gate
	f.mu.Unlock()
	f.t.Cleanup(gate.close)
	return gate
}

func (f *enrichWorkFixture) hitCount(isbn string) int {
	path := "/isbn/" + isbn + ".json"
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.isbnHits[path]
}

func (f *enrichWorkFixture) createWork(title, isbn string, state enrichWorkState) string {
	f.t.Helper()
	work, err := f.lib.CreateWork(f.t.Context(), f.userID, library.CreateWorkInput{
		Title:   title,
		Authors: []string{"Ann Writer"},
		ISBN:    isbn,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.conn.ExecContext(f.t.Context(), `
		UPDATE works
		SET enrichment_status = ?, enrichment_error = ?, enrichment_attempts = ?, enrichment_revisits = ?, enrichment_next_at = ?
		WHERE id = ?`,
		state.status, state.errMsg, state.attempts, state.revisits, state.nextAt, work.ID); err != nil {
		f.t.Fatal(err)
	}
	return work.ID
}

func (f *enrichWorkFixture) readState(workID string) enrichWorkState {
	f.t.Helper()
	var s enrichWorkState
	if err := f.conn.QueryRowContext(f.t.Context(), `
		SELECT enrichment_status, enrichment_error, enrichment_attempts, enrichment_revisits, enrichment_next_at, enrichment_generation
		FROM works WHERE id = ?`, workID).Scan(&s.status, &s.errMsg, &s.attempts, &s.revisits, &s.nextAt, &s.generation); err != nil {
		f.t.Fatal(err)
	}
	return s
}

func (f *enrichWorkFixture) waitForComplete(workID string) {
	f.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if f.readState(workID).status == "complete" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	f.t.Fatalf("work %s never completed enrichment (state=%+v)", workID, f.readState(workID))
}

func assertQueuedResponse(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST enrich = %d: %s, want 202", rec.Code, rec.Body.String())
	}
	var body struct {
		Queued bool `json:"queued"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || !body.Queued {
		t.Fatalf("POST enrich body = %s (%v), want {\"queued\":true}", rec.Body.String(), err)
	}
}

func assertResetPendingState(t *testing.T, got enrichWorkState, wantGen int64) {
	t.Helper()
	if got.status != "pending" || got.errMsg != "" || got.attempts != 0 || got.revisits != 0 || got.nextAt != 0 || got.generation != wantGen {
		t.Fatalf("enrichment state = %+v, want pending with cleared err/attempts/revisits/nextAt and generation %d", got, wantGen)
	}
}

func TestEnrichWorkUnauthenticated(t *testing.T) {
	t.Parallel()
	f := newEnrichWorkFixture(t)
	future := time.Now().Add(24 * time.Hour).UnixMilli()
	const isbn = "9780441172719"
	workID := f.createWork("Locked Primer", isbn, enrichWorkState{
		status:   "failed",
		errMsg:   "upstream timeout",
		attempts: 5,
		revisits: 3,
		nextAt:   future,
	})
	before := f.readState(workID)
	f.startEnricher()

	rec := f.postEnrich(workID, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated POST enrich = %d: %s, want 401", rec.Code, rec.Body.String())
	}
	if after := f.readState(workID); after != before {
		t.Fatalf("enrichment state changed on 401: got %+v, want %+v", after, before)
	}
	time.Sleep(150 * time.Millisecond)
	if hits := f.hitCount(isbn); hits != 0 {
		t.Fatalf("enricher woke on unauthenticated request: %d hits for %s", hits, isbn)
	}
}

func TestEnrichWorkRequeuesAndWakesEnricher(t *testing.T) {
	t.Parallel()
	future := time.Now().Add(24 * time.Hour).UnixMilli()
	cases := []struct {
		name    string
		title   string
		isbn    string
		initial enrichWorkState
	}{
		{
			name:  "completed work",
			title: "Completed Primer",
			isbn:  "9780441172719",
			initial: enrichWorkState{
				status:   "complete",
				revisits: 2,
				nextAt:   future,
			},
		},
		{
			name:  "exhausted failed work",
			title: "Failed Primer",
			isbn:  "9780765326355",
			initial: enrichWorkState{
				status:   "failed",
				errMsg:   "upstream timeout",
				attempts: 5,
				revisits: 3,
				nextAt:   future,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newEnrichWorkFixture(t)
			workID := f.createWork(tc.title, tc.isbn, tc.initial)
			before := f.readState(workID)
			gate := f.setGate(tc.isbn)
			f.startEnricher()

			rec := f.postEnrich(workID, f.cookie)
			assertQueuedResponse(t, rec)

			select {
			case <-gate.entered:
			case <-time.After(10 * time.Second):
				t.Fatalf("enricher never woke for %s", tc.isbn)
			}

			// Upstream is paused before replying, so the persisted requeue state
			// is observable without racing ApplyEnrichment.
			assertResetPendingState(t, f.readState(workID), before.generation+1)

			gate.close()
			f.waitForComplete(workID)
			if hits := f.hitCount(tc.isbn); hits != 1 {
				t.Fatalf("upstream hit count for %s = %d, want 1", tc.isbn, hits)
			}
		})
	}
}
