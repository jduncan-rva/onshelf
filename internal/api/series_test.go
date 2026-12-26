package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/metadata"
)

type seriesTestFixture struct {
	t           *testing.T
	conn        *sql.DB
	lib         *library.Store
	srv         *Server
	aliceID     string
	aliceKey    string
	bobID       string
	bobKey      string
	aliceSeries string
	bobSeries   string
}

func newSeriesTestFixture(t *testing.T, resolver *metadata.Resolver, enricher *metadata.Enricher) *seriesTestFixture {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	authStore := auth.NewStore(conn)
	libStore := library.NewStore(conn, filepath.Join(dir, "covers"))
	srv := NewServer(Config{
		Auth:     authStore,
		Library:  libStore,
		Resolver: resolver,
		Enricher: enricher,
	})

	alice, err := authStore.SetupAdmin(ctx, "alice@example.test", "Alice", "password123")
	if err != nil {
		t.Fatal(err)
	}
	_, aliceKey, err := authStore.CreateAPIKey(ctx, alice.ID, "alice")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := authStore.CreateUser(ctx, "bob@example.test", "Bob", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}
	_, bobKey, err := authStore.CreateAPIKey(ctx, bob.ID, "bob")
	if err != nil {
		t.Fatal(err)
	}

	pos := 1.0
	if _, err := libStore.CreateWork(ctx, alice.ID, library.CreateWorkInput{
		Title:          "Alice Book One",
		Authors:        []string{"Alice Author"},
		SeriesName:     "Alice Saga",
		SeriesPosition: &pos,
		Status:         "read",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := libStore.CreateWork(ctx, bob.ID, library.CreateWorkInput{
		Title:          "Bob Book One",
		Authors:        []string{"Bob Author"},
		SeriesName:     "Bob Saga",
		SeriesPosition: &pos,
		Status:         "reading",
	}); err != nil {
		t.Fatal(err)
	}

	return &seriesTestFixture{
		t:           t,
		conn:        conn,
		lib:         libStore,
		srv:         srv,
		aliceID:     alice.ID,
		aliceKey:    aliceKey,
		bobID:       bob.ID,
		bobKey:      bobKey,
		aliceSeries: seriesIDByName(t, ctx, libStore, alice.ID, "Alice Saga"),
		bobSeries:   seriesIDByName(t, ctx, libStore, bob.ID, "Bob Saga"),
	}
}

func (f *seriesTestFixture) do(method, path, key string) *httptest.ResponseRecorder {
	f.t.Helper()
	req := httptest.NewRequest(method, path, nil)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	rec := httptest.NewRecorder()
	f.srv.ServeHTTP(rec, req)
	return rec
}

type seriesBibState struct {
	status     string
	attempts   int
	errMsg     string
	generation int64
}

func (f *seriesTestFixture) bibState(seriesID string) seriesBibState {
	f.t.Helper()
	var st seriesBibState
	if err := f.conn.QueryRow(
		`SELECT bibliography_status, bibliography_attempts, bibliography_error, bibliography_generation FROM series WHERE id = ?`,
		seriesID,
	).Scan(&st.status, &st.attempts, &st.errMsg, &st.generation); err != nil {
		f.t.Fatalf("read series bibliography state: %v", err)
	}
	return st
}

func TestSeriesEnrichDisabledAndVisibility(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		resolver *metadata.Resolver
	}{
		{"nil resolver", nil},
		{"disabled resolver", metadata.NewResolver(metadata.Config{Disabled: true})},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newSeriesTestFixture(t, tc.resolver, nil)

			if _, err := f.conn.Exec(
				`UPDATE series SET bibliography_status = 'ready', bibliography_attempts = 2, bibliography_error = 'prev', bibliography_generation = 7 WHERE id = ?`,
				f.aliceSeries,
			); err != nil {
				t.Fatal(err)
			}
			before := f.bibState(f.aliceSeries)

			if rec := f.do(http.MethodPost, "/api/v1/series/"+f.aliceSeries+"/enrich", ""); rec.Code != http.StatusUnauthorized {
				t.Fatalf("anon enrich = %d: %s, want 401", rec.Code, rec.Body.String())
			}
			if rec := f.do(http.MethodPost, "/api/v1/series/"+f.aliceSeries+"/enrich", f.bobKey); rec.Code != http.StatusNotFound {
				t.Fatalf("bob on alice enrich = %d: %s, want 404", rec.Code, rec.Body.String())
			}
			if rec := f.do(http.MethodPost, "/api/v1/series/missing-id/enrich", f.aliceKey); rec.Code != http.StatusNotFound {
				t.Fatalf("unknown enrich = %d: %s, want 404", rec.Code, rec.Body.String())
			}

			rec := f.do(http.MethodPost, "/api/v1/series/"+f.aliceSeries+"/enrich", f.aliceKey)
			if rec.Code != http.StatusOK {
				t.Fatalf("disabled enrich = %d: %s, want 200", rec.Code, rec.Body.String())
			}
			var body struct {
				Status string `json:"status"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body.Status != "disabled" {
				t.Fatalf("status = %q, want disabled", body.Status)
			}
			if after := f.bibState(f.aliceSeries); after != before {
				t.Fatalf("disabled enrich mutated state: got %+v, want %+v", after, before)
			}
		})
	}
}

func TestSeriesEnrichEnabledQueuesAndNotifies(t *testing.T) {
	t.Parallel()
	const (
		startupISBN = "9780441172719"
		probeISBN   = "9780765326355"
	)
	probeHit := make(chan struct{}, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, probeISBN) {
			select {
			case probeHit <- struct{}{}:
			default:
			}
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(upstream.Close)

	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	authStore := auth.NewStore(conn)
	libStore := library.NewStore(conn, filepath.Join(dir, "covers"))
	resolver := metadata.NewResolver(metadata.Config{
		OpenLibraryBase: upstream.URL,
		GoogleBooksBase: upstream.URL,
		HTTPClient:      upstream.Client(),
	})
	enricher := metadata.NewEnricher(libStore, resolver)
	srv := NewServer(Config{
		Auth:     authStore,
		Library:  libStore,
		Resolver: resolver,
		Enricher: enricher,
	})

	ctx := context.Background()
	alice, err := authStore.SetupAdmin(ctx, "alice@example.test", "Alice", "password123")
	if err != nil {
		t.Fatal(err)
	}
	_, aliceKey, err := authStore.CreateAPIKey(ctx, alice.ID, "alice")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := authStore.CreateUser(ctx, "bob@example.test", "Bob", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}
	_, bobKey, err := authStore.CreateAPIKey(ctx, bob.ID, "bob")
	if err != nil {
		t.Fatal(err)
	}

	pos := 1.0
	startupWork, err := libStore.CreateWork(ctx, alice.ID, library.CreateWorkInput{
		Title:          "Startup Primer",
		Authors:        []string{"Alice Author"},
		ISBN:           startupISBN,
		SeriesName:     "Alice Saga",
		SeriesPosition: &pos,
	})
	if err != nil {
		t.Fatal(err)
	}
	aliceSeries := seriesIDByName(t, ctx, libStore, alice.ID, "Alice Saga")

	f := &seriesTestFixture{t: t, conn: conn, lib: libStore, srv: srv, aliceSeries: aliceSeries}
	if _, err := conn.Exec(
		`UPDATE series SET bibliography_status = 'failed', bibliography_attempts = 3, bibliography_error = 'boom', bibliography_generation = 4 WHERE id = ?`,
		aliceSeries,
	); err != nil {
		t.Fatal(err)
	}

	enricher.Start()
	t.Cleanup(enricher.Stop)

	// Wait for the startup processOnce pass to finish processing startupWork so
	// the enricher loop is parked waiting on wake/ticker rather than startup work.
	deadline := time.Now().Add(5 * time.Second)
	for {
		var status string
		if err := conn.QueryRow(`SELECT enrichment_status FROM works WHERE id = ?`, startupWork.ID).Scan(&status); err != nil {
			t.Fatal(err)
		}
		if status != "pending" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("startup work stayed pending")
		}
		time.Sleep(10 * time.Millisecond)
	}

	if rec := f.do(http.MethodPost, "/api/v1/series/"+aliceSeries+"/enrich", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anon enrich = %d: %s, want 401", rec.Code, rec.Body.String())
	}
	if rec := f.do(http.MethodPost, "/api/v1/series/"+aliceSeries+"/enrich", bobKey); rec.Code != http.StatusNotFound {
		t.Fatalf("bob on alice enrich = %d: %s, want 404", rec.Code, rec.Body.String())
	}
	if rec := f.do(http.MethodPost, "/api/v1/series/missing-id/enrich", aliceKey); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown enrich = %d: %s, want 404", rec.Code, rec.Body.String())
	}

	// Queue a probe work directly in the store (without calling Notify) so only
	// the series enrich handler's Notify call can wake the enricher before its 30s ticker.
	if _, err := libStore.CreateWork(ctx, alice.ID, library.CreateWorkInput{
		Title:   "Wake Probe",
		Authors: []string{"Probe Author"},
		ISBN:    probeISBN,
	}); err != nil {
		t.Fatal(err)
	}

	rec := f.do(http.MethodPost, "/api/v1/series/"+aliceSeries+"/enrich", aliceKey)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("enrich = %d: %s, want 202", rec.Code, rec.Body.String())
	}
	var body struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status != "pending" {
		t.Fatalf("status = %q, want pending", body.Status)
	}
	// A live enricher may immediately transition status out of pending once woken,
	// so assert the reset retry fields and bumped generation rather than pending.
	st := f.bibState(aliceSeries)
	if st.attempts != 0 || st.errMsg != "" || st.generation != 5 {
		t.Fatalf("after enrich state = %+v, want attempts=0 error=\"\" generation=5", st)
	}

	select {
	case <-probeHit:
	case <-time.After(5 * time.Second):
		t.Fatalf("series enrich did not wake enricher before ticker")
	}
}

func TestSeriesWishlistAndMissingVolumes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newSeriesTestFixture(t, nil, nil)

	// Add position 3 so position 2 is an interior gap and position 4 is trailing.
	pos3 := 3.0
	if _, err := f.lib.CreateWork(ctx, f.aliceID, library.CreateWorkInput{
		Title:          "Alice Book Three",
		Authors:        []string{"Alice Author"},
		SeriesName:     "Alice Saga",
		SeriesPosition: &pos3,
		Status:         "tbr",
	}); err != nil {
		t.Fatal(err)
	}

	year2 := 2020
	year4 := 2024
	pending, err := f.lib.ListPendingSeriesEnrichment(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	var alicePending library.PendingSeries
	for _, p := range pending {
		if p.ID == f.aliceSeries {
			alicePending = p
		}
	}
	if alicePending.ID == "" {
		t.Fatalf("alice series not listed pending: %+v", pending)
	}
	applied, err := f.lib.ApplySeriesEnrichment(ctx, alicePending, []library.SeriesVolume{
		{Position: 2, Title: "Alice Book Two", Authors: []string{"Alice Author"}, ISBN13: "9780441172719", CoverURL: "https://covers.example.com/alice-2.jpg", FirstPublishedYear: &year2},
		{Position: 4, Title: "Alice Book Four", Authors: []string{"Alice Author"}, ISBN13: "9780765326355", CoverURL: "https://covers.example.com/alice-4.jpg", FirstPublishedYear: &year4},
	}, nil)
	if err != nil || !applied {
		t.Fatalf("apply series enrichment = %v, %v", applied, err)
	}

	assertNoMissingVolumeCoverURL := func(label string, raw []byte, vols []map[string]any) {
		t.Helper()
		if strings.Contains(string(raw), "covers.example.com") {
			t.Fatalf("%s leaked third-party cover URL: %s", label, raw)
		}
		for _, mv := range vols {
			if _, ok := mv["cover_url"]; ok {
				t.Fatalf("%s leaked cover_url on missing volume: %+v", label, mv)
			}
		}
	}

	// GET series detail exposes missing_volumes and bibliography_status without internal bibliography_* fields or cover_url.
	detailRec := f.do(http.MethodGet, "/api/v1/series/"+f.aliceSeries, f.aliceKey)
	if detailRec.Code != http.StatusOK {
		t.Fatalf("GET series = %d: %s", detailRec.Code, detailRec.Body.String())
	}
	detailBody := detailRec.Body.String()
	if strings.Contains(strings.ReplaceAll(detailBody, `"bibliography_status":`, ""), "bibliography_") {
		t.Fatalf("series JSON leaked internal bibliography field: %s", detailBody)
	}
	var detailRaw struct {
		MissingVolumes []map[string]any `json:"missing_volumes"`
	}
	if err := json.Unmarshal(detailRec.Body.Bytes(), &detailRaw); err != nil {
		t.Fatal(err)
	}
	assertNoMissingVolumeCoverURL("GET /api/v1/series/{id}", detailRec.Body.Bytes(), detailRaw.MissingVolumes)

	var detail library.SeriesDetail
	if err := json.Unmarshal(detailRec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.BibliographyStatus != "ready" {
		t.Fatalf("bibliography_status = %q, want ready", detail.BibliographyStatus)
	}
	if len(detail.MissingVolumes) != 2 ||
		detail.MissingVolumes[0].Position != 2 || detail.MissingVolumes[0].Trailing ||
		detail.MissingVolumes[1].Position != 4 || !detail.MissingVolumes[1].Trailing {
		t.Fatalf("missing_volumes = %+v", detail.MissingVolumes)
	}

	// GET series list likewise omits cover_url on missing_volumes.
	listRec := f.do(http.MethodGet, "/api/v1/series", f.aliceKey)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/series = %d: %s", listRec.Code, listRec.Body.String())
	}
	var listRaw struct {
		Series []struct {
			ID             string           `json:"id"`
			MissingVolumes []map[string]any `json:"missing_volumes"`
		} `json:"series"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listRaw); err != nil {
		t.Fatal(err)
	}
	var foundListed bool
	for _, s := range listRaw.Series {
		if s.ID == f.aliceSeries {
			foundListed = true
			if len(s.MissingVolumes) != 2 {
				t.Fatalf("listed missing_volumes = %+v", s.MissingVolumes)
			}
			assertNoMissingVolumeCoverURL("GET /api/v1/series", listRec.Body.Bytes(), s.MissingVolumes)
		}
	}
	if !foundListed {
		t.Fatalf("alice series not found in GET /api/v1/series: %s", listRec.Body.String())
	}

	// Auth, validation, visibility, and missing-position errors.
	if rec := f.do(http.MethodPost, "/api/v1/series/"+f.aliceSeries+"/volumes/2/wishlist", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anon wishlist = %d: %s, want 401", rec.Code, rec.Body.String())
	}
	for _, badPos := range []string{"0", "-1", "abc", "1.5"} {
		if rec := f.do(http.MethodPost, "/api/v1/series/"+f.aliceSeries+"/volumes/"+badPos+"/wishlist", f.aliceKey); rec.Code != http.StatusBadRequest {
			t.Fatalf("bad position %q wishlist = %d: %s, want 400", badPos, rec.Code, rec.Body.String())
		}
	}
	if rec := f.do(http.MethodPost, "/api/v1/series/"+f.aliceSeries+"/volumes/2/wishlist", f.bobKey); rec.Code != http.StatusNotFound {
		t.Fatalf("bob on alice wishlist = %d: %s, want 404", rec.Code, rec.Body.String())
	}
	if rec := f.do(http.MethodPost, "/api/v1/series/missing-id/volumes/2/wishlist", f.aliceKey); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown series wishlist = %d: %s, want 404", rec.Code, rec.Body.String())
	}
	if rec := f.do(http.MethodPost, "/api/v1/series/"+f.aliceSeries+"/volumes/9/wishlist", f.aliceKey); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown position wishlist = %d: %s, want 404", rec.Code, rec.Body.String())
	}

	// Valid wishlist commits an unowned TBR work with series name, position, and ISBN.
	wishRec := f.do(http.MethodPost, "/api/v1/series/"+f.aliceSeries+"/volumes/2/wishlist", f.aliceKey)
	if wishRec.Code != http.StatusOK {
		t.Fatalf("wishlist = %d: %s, want 200", wishRec.Code, wishRec.Body.String())
	}
	var work library.WorkDetail
	if err := json.Unmarshal(wishRec.Body.Bytes(), &work); err != nil {
		t.Fatal(err)
	}
	if work.Title != "Alice Book Two" || work.Owned || work.UserBook.Status != "tbr" {
		t.Fatalf("wishlisted work = %+v", work)
	}
	if len(work.Series) != 1 || work.Series[0].ID != f.aliceSeries || work.Series[0].Position == nil || *work.Series[0].Position != 2 {
		t.Fatalf("wishlisted work series = %+v", work.Series)
	}
	var coverSrc string
	if err := f.conn.QueryRow(`SELECT cover_source_url FROM works WHERE id = ?`, work.ID).Scan(&coverSrc); err != nil || coverSrc != "https://covers.example.com/alice-2.jpg" {
		t.Fatalf("wishlisted cover_source_url = %q, err=%v", coverSrc, err)
	}
}

func TestSeriesOpenAPIRoutesAndSchemas(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	spec := string(b)
	for _, want := range []string{
		"    SeriesVolume:",
		"    SeriesDetail:",
		"        missing_volumes:",
		"  /series/{id}/enrich:",
		"  /series/{id}/volumes/{position}/wishlist:",
		`schema: { $ref: "#/components/schemas/SeriesDetail" }`,
		"            series:\n              type: array\n              items: { $ref: \"#/components/schemas/SeriesDetail\" }",
		`items: { $ref: "#/components/schemas/SeriesVolume" }`,
		`schema: { $ref: "#/components/schemas/WorkDetail" }`,
	} {
		if !strings.Contains(spec, want) {
			t.Errorf("openapi.yaml missing %q", want)
		}
	}
	start := strings.Index(spec, "    SeriesVolume:\n")
	if start >= 0 {
		block := spec[start:]
		if end := strings.Index(block[1:], "\n    SeriesEntry:"); end >= 0 {
			block = block[:end+1]
		}
		if strings.Contains(block, "cover_url") {
			t.Errorf("SeriesVolume schema must not expose cover_url:\n%s", block)
		}
	}
}
