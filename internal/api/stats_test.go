package api

import (
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
)

func TestStatsAPIListening(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	authStore := auth.NewStore(conn)
	user, token := createUserAndToken(t, authStore, "stats@example.test", "Stats", "admin", true)
	_, otherToken := createUserAndToken(t, authStore, "stats-other@example.test", "Other", "member", false)
	store := library.NewStore(conn, filepath.Join(dir, "covers"))
	work, err := store.CreateWork(t.Context(), user.ID, library.CreateWorkInput{Title: "Audio"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = conn.ExecContext(t.Context(), `INSERT INTO read_runs(id,user_id,work_id,format,status,finished_at,duration_seconds,created_at) VALUES ('run',?,?,'audiobook','finished','2026-01-01',300,0)`, user.ID, work.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(t.Context(), `INSERT INTO read_runs(id,user_id,work_id,status,finished_at,pages_read,created_at) VALUES ('older',?,?,'finished','2025-01-01',500,0)`, user.ID, work.ID); err != nil {
		t.Fatal(err)
	}
	rating := 4.5
	if _, err := store.UpsertUserState(t.Context(), user.ID, work.ID, library.UserStateInput{Rating: &rating}); err != nil {
		t.Fatal(err)
	}
	srv := newTestServer(t, Config{Auth: authStore, Library: store})
	req := httptest.NewRequest("GET", "/api/v1/stats?year=2026", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Fatalf("unauthenticated: %d %s", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest("GET", "/api/v1/stats?year=2026", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("stats: %d %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Summary struct {
			Year  int `json:"listening_seconds_this_year"`
			Total int `json:"listening_seconds_total"`
		} `json:"summary"`
		Years []struct {
			Seconds int `json:"listening_seconds"`
		} `json:"books_by_year"`
		Lengths struct {
			Year    []library.LabelCount `json:"year"`
			AllTime []library.LabelCount `json:"all_time"`
		} `json:"length_distribution"`
		Genres map[string][]library.LabelCount   `json:"genre_breakdown"`
		Tags   map[string][]library.LabelCount   `json:"tag_breakdown"`
		Rating map[string][]library.FormatRating `json:"rating_by_format"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Summary.Year != 300 || body.Summary.Total != 300 || len(body.Years) != 2 || body.Years[1].Seconds != 300 {
		t.Fatalf("stats: %s", rec.Body.String())
	}
	// The seeded run has no page count, so each scope has four fixed buckets with the run in unknown.
	for name, tc := range map[string]struct {
		buckets []library.LabelCount
		long    int
	}{"year": {body.Lengths.Year, 0}, "all_time": {body.Lengths.AllTime, 1}} {
		if !reflect.DeepEqual(tc.buckets, []library.LabelCount{{Label: "short", Count: 0}, {Label: "medium", Count: 0}, {Label: "long", Count: tc.long}, {Label: "unknown", Count: 1}}) {
			t.Fatalf("length_distribution %s: %s", name, rec.Body.String())
		}
	}
	req = httptest.NewRequest("GET", "/api/v1/stats?year=2026", nil)
	req.Header.Set("Authorization", "Bearer "+otherToken)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("other stats: %d %s", rec.Code, rec.Body.String())
	}
	var other struct {
		Lengths struct {
			Year    []library.LabelCount `json:"year"`
			AllTime []library.LabelCount `json:"all_time"`
		} `json:"length_distribution"`
		Rating map[string][]library.FormatRating `json:"rating_by_format"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &other); err != nil {
		t.Fatal(err)
	}
	zero := []library.LabelCount{{Label: "short"}, {Label: "medium"}, {Label: "long"}, {Label: "unknown"}}
	if !reflect.DeepEqual(other.Lengths.Year, zero) || !reflect.DeepEqual(other.Lengths.AllTime, zero) {
		t.Fatalf("other lengths: %s", rec.Body.String())
	}
	for _, scope := range []string{"year", "all_time"} {
		if !reflect.DeepEqual(other.Rating[scope], []library.FormatRating{}) {
			t.Fatalf("other rating_by_format.%s: %s", scope, rec.Body.String())
		}
	}
	for name, scoped := range map[string]map[string][]library.LabelCount{"genre_breakdown": body.Genres, "tag_breakdown": body.Tags} {
		for _, scope := range []string{"year", "all_time"} {
			if scoped[scope] == nil {
				t.Fatalf("%s.%s missing or null: %s", name, scope, rec.Body.String())
			}
		}
	}
	for _, scope := range []string{"year", "all_time"} {
		if body.Rating[scope] == nil {
			t.Fatalf("rating_by_format.%s missing or null: %s", scope, rec.Body.String())
		}
	}
	// The 2026 run is audiobook; the undated-format 2025 run is stored as unknown and only counts all time.
	if want := []library.FormatRating{{Label: "audiobook", Average: 4.5, Count: 1}}; !reflect.DeepEqual(body.Rating["year"], want) {
		t.Fatalf("rating_by_format.year: got %+v want %+v", body.Rating["year"], want)
	}
	if want := []library.FormatRating{{Label: "audiobook", Average: 4.5, Count: 1}, {Label: "unknown", Average: 4.5, Count: 1}}; !reflect.DeepEqual(body.Rating["all_time"], want) {
		t.Fatalf("rating_by_format.all_time: got %+v want %+v", body.Rating["all_time"], want)
	}
}

func TestStatsAPIAvailableYears(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	authStore := auth.NewStore(conn)
	user, token := createUserAndToken(t, authStore, "years@example.test", "Years", "admin", true)
	if _, err := conn.ExecContext(t.Context(), `INSERT INTO reading_goals(user_id, year, books, updated_at) VALUES (?, '2018', 3, 0)`, user.ID); err != nil {
		t.Fatal(err)
	}
	srv := newTestServer(t, Config{Auth: authStore, Library: library.NewStore(conn, filepath.Join(dir, "covers"))})
	get := func(url string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", url, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}
	rec := get("/api/v1/stats?year=2018")
	if rec.Code != 200 {
		t.Fatalf("stats: %d %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Year           string   `json:"year"`
		AvailableYears []string `json:"available_years"`
		Goal           *struct {
			Books int `json:"books"`
		} `json:"goal"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Year != "2018" || len(body.AvailableYears) < 1 || body.AvailableYears[len(body.AvailableYears)-1] != "2018" || body.Goal == nil || body.Goal.Books != 3 {
		t.Fatalf("stats: %s", rec.Body.String())
	}
	if rec := get("/api/v1/stats?year=bogus"); rec.Code != 400 {
		t.Fatalf("malformed year: %d %s", rec.Code, rec.Body.String())
	}
}

func TestStatsAPIDNFSummary(t *testing.T) {
	t.Parallel()
	dnf := "dnf"
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	authStore := auth.NewStore(conn)
	user, token := createUserAndToken(t, authStore, "dnf@example.test", "Dnf", "admin", true)
	other, otherToken := createUserAndToken(t, authStore, "dnf2@example.test", "Dnf2", "member", false)
	_, emptyToken := createUserAndToken(t, authStore, "dnf-empty@example.test", "DnfEmpty", "member", false)
	store := library.NewStore(conn, filepath.Join(dir, "covers"))
	ctx := t.Context()
	work, err := store.CreateWork(ctx, user.ID, library.CreateWorkInput{Title: "Quit"})
	if err != nil {
		t.Fatal(err)
	}
	statusOnly, err := store.CreateWork(ctx, user.ID, library.CreateWorkInput{Title: "Paused"})
	if err != nil {
		t.Fatal(err)
	}
	addRun := func(uid, workID, status, finishedAt string) {
		t.Helper()
		revealWorkTo(t, conn, uid, workID)
		if _, err := store.AddReadRun(ctx, uid, workID, library.ReadRunInput{Status: status, FinishedAt: finishedAt}); err != nil {
			t.Fatal(err)
		}
	}
	setDNF := func(uid, workID string) {
		t.Helper()
		revealWorkTo(t, conn, uid, workID)
		if _, err := store.UpsertUserState(ctx, uid, workID, library.UserStateInput{Status: &dnf}); err != nil {
			t.Fatal(err)
		}
	}
	// First caller: two 2026 DNFs, one 2020 DNF, one undated DNF, one year-only DNF, and one finished run on the shared work.
	for _, d := range []string{"2026-02-01", "2026-03-01", "2020-01-01", "", "2026"} {
		addRun(user.ID, work.ID, "dnf", d)
	}
	addRun(user.ID, work.ID, "finished", "2026-04-01")
	setDNF(user.ID, work.ID)
	// Second caller: distinct nonzero DNFs on the shared work across 2026 and 2020, plus a status-only DNF work.
	for _, d := range []string{"2026-05-01", "2020-06-01", "2020-07-01"} {
		addRun(other.ID, work.ID, "dnf", d)
	}
	setDNF(other.ID, work.ID)
	setDNF(other.ID, statusOnly.ID)

	srv := newTestServer(t, Config{Auth: authStore, Library: store})
	get := func(tok, year string) (int, string) {
		t.Helper()
		req := httptest.NewRequest("GET", "/api/v1/stats?year="+year, nil)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	if code, _ := get("", "2026"); code != 401 {
		t.Fatalf("unauthenticated: %d", code)
	}
	cases := []struct {
		name              string
		token, year       string
		wantYear, wantAll int
		wantCurrentWorks  int
	}{
		{name: "first caller 2026", token: token, year: "2026", wantYear: 2, wantAll: 5, wantCurrentWorks: 1},
		{name: "first caller 2020", token: token, year: "2020", wantYear: 1, wantAll: 5, wantCurrentWorks: 1},
		{name: "first caller empty year", token: token, year: "2019", wantYear: 0, wantAll: 5, wantCurrentWorks: 1},
		{name: "second caller 2026", token: otherToken, year: "2026", wantYear: 1, wantAll: 3, wantCurrentWorks: 2},
		{name: "second caller 2020", token: otherToken, year: "2020", wantYear: 2, wantAll: 3, wantCurrentWorks: 2},
		{name: "second caller empty year", token: otherToken, year: "2019", wantYear: 0, wantAll: 3, wantCurrentWorks: 2},
		{name: "zero-data caller 2026", token: emptyToken, year: "2026", wantYear: 0, wantAll: 0, wantCurrentWorks: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, body := get(tc.token, tc.year)
			if code != 200 {
				t.Fatalf("stats: %d %s", code, body)
			}
			var got struct {
				Year string                     `json:"year"`
				DNF  map[string]json.RawMessage `json:"dnf_summary"`
			}
			if err := json.Unmarshal([]byte(body), &got); err != nil {
				t.Fatal(err)
			}
			if got.Year != tc.year {
				t.Fatalf("year: got %q want %q", got.Year, tc.year)
			}
			want := map[string]int{
				"year":          tc.wantYear,
				"all_time":      tc.wantAll,
				"current_works": tc.wantCurrentWorks,
			}
			if len(got.DNF) != len(want) {
				t.Fatalf("dnf_summary keys: got %v want %v", got.DNF, want)
			}
			for key, wantVal := range want {
				raw, ok := got.DNF[key]
				if !ok {
					t.Fatalf("dnf_summary missing %q: %v", key, got.DNF)
				}
				gotVal, err := strconv.Atoi(string(raw))
				if err != nil {
					t.Fatalf("dnf_summary.%s not an integer JSON number: %s (%v)", key, raw, err)
				}
				if gotVal != wantVal {
					t.Fatalf("dnf_summary.%s: got %d want %d", key, gotVal, wantVal)
				}
			}
		})
	}
}

func TestStatsAPIUnownedTBR(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	authStore := auth.NewStore(conn)
	user, token := createUserAndToken(t, authStore, "tbr@example.test", "Tbr", "admin", true)
	other, otherToken := createUserAndToken(t, authStore, "tbr2@example.test", "Tbr2", "member", false)
	_, emptyToken := createUserAndToken(t, authStore, "tbr-empty@example.test", "TbrEmpty", "member", false)
	store := library.NewStore(conn, filepath.Join(dir, "covers"))
	ctx := t.Context()
	newWork := func(creatorID, title string) string {
		t.Helper()
		w, err := store.CreateWork(ctx, creatorID, library.CreateWorkInput{Title: title})
		if err != nil {
			t.Fatal(err)
		}
		return w.ID
	}
	setStatus := func(userID, workID, status string) {
		t.Helper()
		if _, err := store.UpsertUserState(ctx, userID, workID, library.UserStateInput{Status: &status}); err != nil {
			t.Fatal(err)
		}
	}
	addCopy := func(ownerID, workID, format string, qty int) {
		t.Helper()
		if _, err := store.AddCopy(ctx, ownerID, workID, library.CopyInput{Format: format, Quantity: qty}); err != nil {
			t.Fatal(err)
		}
	}

	// Multiple copy rows and quantity > 1 on one work, plus a copy created by other.
	ownedMulti := newWork(user.ID, "Owned multi-copy TBR")
	ownedOtherCopy := newWork(other.ID, "Owned by other")
	ownedReadByUser := newWork(user.ID, "Owned read by caller")
	addCopy(user.ID, ownedMulti, "hardcover", 2)
	addCopy(user.ID, ownedMulti, "ebook", 3)
	addCopy(other.ID, ownedOtherCopy, "audiobook", 1)
	addCopy(user.ID, ownedReadByUser, "paperback", 1)

	setStatus(user.ID, ownedMulti, "tbr")
	setStatus(other.ID, ownedMulti, "read")
	setStatus(other.ID, ownedOtherCopy, "tbr")
	setStatus(user.ID, ownedReadByUser, "read")

	unownedTBR := newWork(user.ID, "Wishlist")
	otherTBR := newWork(other.ID, "Other wishlist")
	setStatus(user.ID, unownedTBR, "tbr")
	setStatus(other.ID, otherTBR, "tbr")
	// Add a second distinct unowned TBR for other.
	otherTBR2 := newWork(other.ID, "Other wishlist 2")
	setStatus(other.ID, otherTBR2, "tbr")

	srv := newTestServer(t, Config{Auth: authStore, Library: store})
	getSummary := func(tok, year string) map[string]json.RawMessage {
		t.Helper()
		req := httptest.NewRequest("GET", "/api/v1/stats?year="+year, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("stats year=%s: %d %s", year, rec.Code, rec.Body.String())
		}
		var got struct {
			Summary map[string]json.RawMessage `json:"summary"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		return got.Summary
	}
	for _, tc := range []struct {
		name                           string
		token, year                    string
		wantOwnedUnread, wantUnownedTB int
	}{
		{"caller 2026", token, "2026", 1, 1},
		{"caller 2019", token, "2019", 1, 1},
		{"other 2026", otherToken, "2026", 1, 2},
		{"other 2019", otherToken, "2019", 1, 2},
		{"empty user 2026", emptyToken, "2026", 0, 0},
		{"empty user 2019", emptyToken, "2019", 0, 0},
	} {
		summary := getSummary(tc.token, tc.year)
		for key, want := range map[string]int{
			"owned_unread": tc.wantOwnedUnread,
			"unowned_tbr":  tc.wantUnownedTB,
		} {
			raw, ok := summary[key]
			if !ok {
				t.Fatalf("%s: summary missing %q: %v", tc.name, key, summary)
			}
			got, err := strconv.Atoi(string(raw))
			if err != nil {
				t.Fatalf("%s: summary.%s not an integer JSON number: %s (%v)", tc.name, key, raw, err)
			}
			if got != want {
				t.Fatalf("%s: summary.%s=%d want %d", tc.name, key, got, want)
			}
		}
	}
}

func TestStatsAPIGenreTagRankingIsolation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "api.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	authStore := auth.NewStore(conn)
	one, oneToken := createUserAndToken(t, authStore, "rank-one@example.test", "One", "admin", true)
	two, twoToken := createUserAndToken(t, authStore, "rank-two@example.test", "Two", "member", false)
	_, emptyToken := createUserAndToken(t, authStore, "rank-empty@example.test", "Empty", "member", false)
	store := library.NewStore(conn, filepath.Join(dir, "covers"))
	ctx := t.Context()
	shared := func(title string, genres []string) string {
		w, err := store.CreateWork(ctx, one.ID, library.CreateWorkInput{Title: title})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.UpdateWork(ctx, one.ID, w.ID, library.UpdateWorkInput{Genres: &genres}); err != nil {
			t.Fatal(err)
		}
		return w.ID
	}
	w1 := shared("Shared One", []string{"Fantasy", "Adventure"})
	w2 := shared("Shared Two", []string{"fantasy", "Mystery"})
	tags := func(uid, work string, tags []string) {
		t.Helper()
		revealWorkTo(t, conn, uid, work)
		if _, err := store.UpsertUserState(ctx, uid, work, library.UserStateInput{Tags: tags}); err != nil {
			t.Fatal(err)
		}
	}
	tags(one.ID, w1, []string{"Cozy", "Favorite"})
	tags(one.ID, w2, []string{"Cozy"})
	tags(two.ID, w1, []string{"Brooding"})
	tags(two.ID, w2, []string{"Gift"})
	run := func(uid, work, date string) {
		t.Helper()
		if _, err := store.AddReadRun(ctx, uid, work, library.ReadRunInput{Status: "finished", FinishedAt: date}); err != nil {
			t.Fatal(err)
		}
	}
	run(one.ID, w1, "2026-01-10")
	run(one.ID, w1, "2026-02-10") // reread
	run(one.ID, w2, "2025-06-01")
	run(one.ID, w2, "2026-03-01")
	run(two.ID, w1, "2026-04-01")
	run(two.ID, w2, "2026-05-01")
	run(two.ID, w2, "2025-01-01")

	srv := newTestServer(t, Config{Auth: authStore, Library: store})
	type breakdown struct {
		Genres map[string][]library.LabelCount `json:"genre_breakdown"`
		Tags   map[string][]library.LabelCount `json:"tag_breakdown"`
	}
	get := func(token, year string) breakdown {
		t.Helper()
		req := httptest.NewRequest("GET", "/api/v1/stats?year="+year, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("stats year=%s: %d %s", year, rec.Code, rec.Body.String())
		}
		var got breakdown
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	empty := []library.LabelCount{}
	c := func(label string, count int) library.LabelCount {
		return library.LabelCount{Label: label, Count: count}
	}
	for _, tc := range []struct {
		name, token, year                        string
		genresYear, genresAll, tagsYear, tagsAll []library.LabelCount
	}{
		{"one 2026", oneToken, "2026",
			[]library.LabelCount{c("Fantasy", 3), c("Adventure", 2), c("Mystery", 1)},
			[]library.LabelCount{c("Fantasy", 4), c("Adventure", 2), c("Mystery", 2)},
			[]library.LabelCount{c("Cozy", 3), c("Favorite", 2)},
			[]library.LabelCount{c("Cozy", 4), c("Favorite", 2)}},
		{"two 2026", twoToken, "2026",
			[]library.LabelCount{c("Fantasy", 2), c("Adventure", 1), c("Mystery", 1)},
			[]library.LabelCount{c("Fantasy", 3), c("Mystery", 2), c("Adventure", 1)},
			[]library.LabelCount{c("Brooding", 1), c("Gift", 1)},
			[]library.LabelCount{c("Gift", 2), c("Brooding", 1)}},
		{"one empty year", oneToken, "2019",
			empty,
			[]library.LabelCount{c("Fantasy", 4), c("Adventure", 2), c("Mystery", 2)},
			empty,
			[]library.LabelCount{c("Cozy", 4), c("Favorite", 2)}},
		{"no runs", emptyToken, "2026", empty, empty, empty, empty},
	} {
		got := get(tc.token, tc.year)
		for name, pair := range map[string][2][]library.LabelCount{
			"genres year": {got.Genres["year"], tc.genresYear},
			"genres all":  {got.Genres["all_time"], tc.genresAll},
			"tags year":   {got.Tags["year"], tc.tagsYear},
			"tags all":    {got.Tags["all_time"], tc.tagsAll},
		} {
			// DeepEqual against an empty non-nil slice also rejects JSON null.
			if !reflect.DeepEqual(pair[0], pair[1]) {
				t.Fatalf("%s %s: got %+v want %+v", tc.name, name, pair[0], pair[1])
			}
		}
	}
}
