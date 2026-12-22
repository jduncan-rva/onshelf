package audiobookshelf

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/library"
)

func inventoryBook(id, title string, audio bool) map[string]any {
	return map[string]any{
		"id": id, "mediaType": "book", "url": "https://evil.example",
		"media": map[string]any{
			"metadata":      map[string]any{"title": title, "authorName": "Author"},
			"numAudioFiles": map[bool]int{true: 1, false: 0}[audio],
		},
	}
}

func writeInventoryPage(w http.ResponseWriter, page, total int, results []map[string]any) {
	_ = json.NewEncoder(w).Encode(map[string]any{"results": results, "page": page, "total": total, "limit": inventoryPageSize})
}

type inventoryMock struct {
	mode        atomic.Int32
	pageEntered chan struct{}
}

func (m *inventoryMock) serve(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/abs/api/me":
		if r.Header.Get("Authorization") == "Bearer alice" {
			fmt.Fprint(w, `{"id":"alice","mediaProgress":[{"libraryItemId":"shared","duration":120,"progress":1,"isFinished":true}]}`)
		} else {
			fmt.Fprint(w, `{"id":"bob"}`)
		}
	case "/abs/api/items/shared":
		_ = json.NewEncoder(w).Encode(inventoryBook("shared", "Shared", true))
	case "/abs/api/libraries":
		fmt.Fprint(w, `{"libraries":[{"id":"books","mediaType":"book"},{"id":"podcasts","mediaType":"podcast"}]}`)
	case "/abs/api/libraries/books/items":
		m.servePage(w, r)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (m *inventoryMock) servePage(w http.ResponseWriter, r *http.Request) {
	shared := inventoryBook("shared", "Shared", true)
	if r.Header.Get("Authorization") == "Bearer bob" {
		writeInventoryPage(w, 0, 1, []map[string]any{shared})
		return
	}
	mode := m.mode.Load()
	if mode == 5 {
		writeInventoryPage(w, 0, 0, []map[string]any{})
		return
	}
	if r.URL.Query().Get("page") == "0" {
		results := []map[string]any{shared}
		for i := 1; i < inventoryPageSize; i++ {
			results = append(results, inventoryBook(fmt.Sprintf("ebook_%d", i), "Ebook", false))
		}
		writeInventoryPage(w, 0, inventoryPageSize+1, results)
		return
	}
	switch mode {
	case 1:
		http.Error(w, "raw secret", http.StatusUnauthorized)
	case 2:
		fmt.Fprint(w, `{"results":[], "total":101,"page":1,"limit":100}`)
	case 3:
		writeInventoryPage(w, 1, inventoryPageSize+1, []map[string]any{shared})
	case 4:
		writeInventoryPage(w, 1, inventoryPageSize+1, []map[string]any{inventoryBook("../secret", "Unsafe", true)})
	case 6:
		close(m.pageEntered)
		<-r.Context().Done()
	case 7:
		fmt.Fprint(w, `{"results":null,"total":101,"limit":100,"page":1}`)
	default:
		writeInventoryPage(w, 1, inventoryPageSize+1, []map[string]any{inventoryBook("unstarted", "Unstarted", true)})
	}
}

func TestServiceInventoryReconciliation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newServiceFixture(t)
	mock := &inventoryMock{pageEntered: make(chan struct{})}
	upstream := httptest.NewServer(http.HandlerFunc(mock.serve))
	t.Cleanup(upstream.Close)
	base := upstream.URL + "/abs"
	manual, err := fx.lib.CreateWork(ctx, fx.alice.ID, library.CreateWorkInput{Title: "Shared", Authors: []string{"Author"}, Format: "paperback", Owned: true})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := NewService(Config{DB: fx.conn, Library: fx.lib, DataDir: fx.dir, AllowedURLsEnv: base})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Stop)
	for user, token := range map[string]string{fx.alice.ID: "alice", fx.bob.ID: "bob"} {
		if _, err := svc.SaveCredentials(ctx, user, base, token); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.TestConnection(ctx, fx.alice.ID); err != nil {
		t.Fatal(err)
	}
	assertWorkCount(t, fx.lib, fx.alice.ID, 1)
	syncInventoryUser(t, svc, fx.alice.ID)
	assertWorkCount(t, fx.lib, fx.alice.ID, 2)
	sharedID := assertInventoryShared(t, fx, manual.ID, base, true)
	assertUnstartedInventory(t, fx, base)
	syncInventoryUser(t, svc, fx.alice.ID)
	if id := assertInventoryShared(t, fx, manual.ID, base, true); id != sharedID {
		t.Fatalf("managed copy ID changed: %s -> %s", sharedID, id)
	}
	for _, mode := range []int32{1, 2, 3, 4, 7} {
		mock.mode.Store(mode)
		if _, err := svc.SyncUser(ctx, fx.alice.ID); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("mode %d: expected redacted failure, got %v", mode, err)
		}
		assertUnstartedInventory(t, fx, base)
	}
	assertCanceledInventory(t, svc, fx, mock, base)
	syncInventoryUser(t, svc, fx.bob.ID)
	mock.mode.Store(5)
	syncInventoryUser(t, svc, fx.alice.ID)
	assertWorkCount(t, fx.lib, fx.alice.ID, 1)
	if id := assertInventoryShared(t, fx, manual.ID, base, true); id != sharedID {
		t.Fatalf("Bob's retained observation changed managed copy ID: %s", id)
	}
	if err := svc.DeleteCredentials(ctx, fx.bob.ID); err != nil {
		t.Fatal(err)
	}
	assertInventoryShared(t, fx, manual.ID, base, false)
}

func syncInventoryUser(t *testing.T, svc *Service, user string) {
	t.Helper()
	if _, err := svc.SyncUser(context.Background(), user); err != nil {
		t.Fatal(err)
	}
}

func assertInventoryShared(t *testing.T, fx *serviceFixture, workID, base string, managed bool) string {
	t.Helper()
	d, err := fx.lib.GetWork(context.Background(), fx.alice.ID, workID)
	want := 1
	if managed {
		want++
	}
	if err != nil || len(d.Copies) != want || len(d.ReadRuns) != 1 {
		t.Fatalf("shared work detail: %+v (%v)", d, err)
	}
	for _, copy := range d.Copies {
		if copy.AudiobookshelfURL == base+"/item/shared" && managed && copy.Format == "audiobook" {
			return copy.ID
		}
	}
	if managed {
		t.Fatalf("missing managed audiobook copy: %+v", d.Copies)
	}
	return ""
}

func assertUnstartedInventory(t *testing.T, fx *serviceFixture, base string) {
	t.Helper()
	works, n, err := fx.lib.ListWorks(context.Background(), fx.alice.ID, library.ListFilter{Query: "Unstarted"})
	if err != nil || n != 1 {
		t.Fatalf("unstarted work count=%d (%v)", n, err)
	}
	d, err := fx.lib.GetWork(context.Background(), fx.alice.ID, works[0].ID)
	if err != nil || len(d.Copies) != 1 || d.Copies[0].AudiobookshelfURL != base+"/item/unstarted" || len(d.ReadRuns) != 0 || d.UserStatus != "none" {
		t.Fatalf("unstarted work detail: %+v (%v)", d, err)
	}
}

func TestClientInventoryRejectsUnsafeLibraryIDs(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"../other", "foo%2fbar", "foo%252fbar", "https://evil.example", "foo\\bar", "foo\nbar"} {
		t.Run(id, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/libraries" {
					t.Errorf("unexpected request: %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"libraries": []inventoryLibrary{{ID: id, MediaType: "book"}}})
			}))
			defer upstream.Close()
			c, err := NewClient([]string{upstream.URL}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.FetchInventory(context.Background(), upstream.URL, "token"); err == nil {
				t.Fatal("unsafe library ID accepted")
			}
			if _, err := c.FetchItem(context.Background(), upstream.URL, "token", id); err == nil {
				t.Fatal("unsafe item ID accepted")
			}
		})
	}
}

func assertCanceledInventory(t *testing.T, svc *Service, fx *serviceFixture, mock *inventoryMock, base string) {
	t.Helper()
	mock.mode.Store(6)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := svc.SyncUser(ctx, fx.alice.ID)
		done <- err
	}()
	waitForGate(t, mock.pageEntered, "inventory second page")
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled inventory sync: %v", err)
	}
	assertUnstartedInventory(t, fx, base)
}

func assertObservationCount(t *testing.T, conn *sql.DB, userID string, want int) {
	t.Helper()
	var got int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM audiobookshelf_copy_observations WHERE user_id = ?`, userID).Scan(&got); err != nil {
		t.Fatalf("count observations: %v", err)
	}
	if got != want {
		t.Fatalf("observation count = %d, want %d", got, want)
	}
}

func inventoryBookWithMedia(id string, media map[string]any) map[string]any {
	return map[string]any{"id": id, "mediaType": "book", "media": media}
}

func singleBookLibraryHandler(pageHandler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/abs/api/libraries":
			fmt.Fprint(w, `{"libraries":[{"id":"books","mediaType":"book"}]}`)
		case "/abs/api/libraries/books/items":
			pageHandler(w, r)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func singleItemPageHandler(item map[string]any) http.HandlerFunc {
	return singleBookLibraryHandler(func(w http.ResponseWriter, r *http.Request) {
		writeInventoryPage(w, 0, 1, []map[string]any{item})
	})
}

func twoBookLibrariesHandler(pageHandler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/abs/api/libraries":
			fmt.Fprint(w, `{"libraries":[{"id":"lib1","mediaType":"book"},{"id":"lib2","mediaType":"book"}]}`)
		case "/abs/api/libraries/lib1/items", "/abs/api/libraries/lib2/items":
			pageHandler(w, r)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func TestServiceInventoryRejectsMalformedSnapshots(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newServiceFixture(t)

	var mu sync.RWMutex
	var inventoryHandler http.HandlerFunc
	setHandler := func(h http.HandlerFunc) {
		mu.Lock()
		inventoryHandler = h
		mu.Unlock()
	}

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/abs/api/me":
			fmt.Fprint(w, `{"id":"alice","mediaProgress":[{"libraryItemId":"shared","duration":120,"progress":1,"isFinished":true}]}`)
		case "/abs/api/items/shared":
			_ = json.NewEncoder(w).Encode(inventoryBook("shared", "Shared", true))
		default:
			mu.RLock()
			h := inventoryHandler
			mu.RUnlock()
			h(w, r)
		}
	}))
	t.Cleanup(upstream.Close)
	base := upstream.URL + "/abs"

	manual, err := fx.lib.CreateWork(ctx, fx.alice.ID, library.CreateWorkInput{
		Title: "Shared", Authors: []string{"Author"}, Format: "paperback", Owned: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := NewService(Config{DB: fx.conn, Library: fx.lib, DataDir: fx.dir, AllowedURLsEnv: base})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Stop)
	if _, err := svc.SaveCredentials(ctx, fx.alice.ID, base, "alice-secret-token"); err != nil {
		t.Fatal(err)
	}

	// Baseline snapshot includes a podcast library, a podcast item in the book library,
	// and every explicitly non-audio book representation; all must be skipped cleanly.
	setHandler(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/abs/api/libraries":
			fmt.Fprint(w, `{"libraries":[{"id":"books","mediaType":"book"},{"id":"podcasts","mediaType":"podcast"}]}`)
		case "/abs/api/libraries/books/items":
			results := []map[string]any{
				inventoryBook("shared", "Shared", true),
				inventoryBook("unstarted", "Unstarted", true),
				{"id": "pod_in_books", "mediaType": "podcast", "media": map[string]any{"metadata": map[string]any{"title": "Podcast"}}},
				inventoryBookWithMedia("zero_files", map[string]any{"metadata": map[string]any{"title": "Zero Files"}, "numAudioFiles": 0}),
				inventoryBookWithMedia("zero_tracks", map[string]any{"metadata": map[string]any{"title": "Zero Tracks"}, "numTracks": 0}),
				inventoryBookWithMedia("empty_files", map[string]any{"metadata": map[string]any{"title": "Empty Files"}, "audioFiles": []any{}}),
				inventoryBookWithMedia("empty_tracks", map[string]any{"metadata": map[string]any{"title": "Empty Tracks"}, "tracks": []any{}}),
				inventoryBookWithMedia("ebook_file", map[string]any{"metadata": map[string]any{"title": "Ebook File"}, "ebookFile": map[string]any{"ino": "eb1"}}),
				inventoryBookWithMedia("ebook_format", map[string]any{"metadata": map[string]any{"title": "Ebook Format"}, "ebookFormat": "epub"}),
			}
			writeInventoryPage(w, 0, len(results), results)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	syncInventoryUser(t, svc, fx.alice.ID)
	assertWorkCount(t, fx.lib, fx.alice.ID, 2)
	assertObservationCount(t, fx.conn, fx.alice.ID, 2)
	sharedID := assertInventoryShared(t, fx, manual.ID, base, true)
	assertUnstartedInventory(t, fx, base)

	overCapLibraries := make([]inventoryLibrary, maxInventoryLibraries+1)
	for i := range overCapLibraries {
		overCapLibraries[i] = inventoryLibrary{ID: fmt.Sprintf("lib_%d", i), MediaType: "book"}
	}
	overCapLibrariesJSON, err := json.Marshal(map[string]any{"libraries": overCapLibraries})
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		handler http.HandlerFunc
	}{
		// FetchInventory library guards.
		{
			name: "library_invalid_media_type",
			handler: func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, `{"libraries":[{"id":"secret","mediaType":"video"}]}`)
			},
		},
		{
			name: "library_duplicate_id",
			handler: func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, `{"libraries":[{"id":"books","mediaType":"book"},{"id":"books","mediaType":"book"}]}`)
			},
		},
		{
			name: "libraries_missing",
			handler: func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, `{}`)
			},
		},
		{
			name: "libraries_null",
			handler: func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, `{"libraries":null}`)
			},
		},
		{
			name: "libraries_over_cap",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write(overCapLibrariesJSON)
			},
		},
		// inventoryPage.valid guards.
		{
			name: "total_changes_between_pages",
			handler: singleBookLibraryHandler(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("page") == "0" {
					results := make([]map[string]any, inventoryPageSize)
					for i := range results {
						results[i] = inventoryBook(fmt.Sprintf("b_%d", i), "Ebook", false)
					}
					writeInventoryPage(w, 0, inventoryPageSize+1, results)
					return
				}
				writeInventoryPage(w, 1, inventoryPageSize+2, []map[string]any{inventoryBook("extra", "Extra", true)})
			}),
		},
		{
			name: "limit_mismatch",
			handler: singleBookLibraryHandler(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results": []map[string]any{inventoryBook("shared", "Shared", true)},
					"total":   1, "page": 0, "limit": inventoryPageSize - 1,
				})
			}),
		},
		{
			name: "page_mismatch",
			handler: singleBookLibraryHandler(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results": []map[string]any{inventoryBook("shared", "Shared", true)},
					"total":   1, "page": 1, "limit": inventoryPageSize,
				})
			}),
		},
		{
			name: "collapseseries_true",
			handler: singleBookLibraryHandler(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results":        []map[string]any{inventoryBook("shared", "Shared", true)},
					"total":          1, "page": 0, "limit": inventoryPageSize,
					"collapseseries": true,
				})
			}),
		},
		{
			name: "page_invalid_media_type",
			handler: singleBookLibraryHandler(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results":   []map[string]any{inventoryBook("shared", "Shared", true)},
					"total":     1, "page": 0, "limit": inventoryPageSize,
					"mediaType": "podcast",
				})
			}),
		},
		{
			name: "total_negative",
			handler: singleBookLibraryHandler(func(w http.ResponseWriter, r *http.Request) {
				writeInventoryPage(w, 0, -1, []map[string]any{})
			}),
		},
		{
			name: "total_over_cap",
			handler: singleBookLibraryHandler(func(w http.ResponseWriter, r *http.Request) {
				writeInventoryPage(w, 0, maxInventoryItems+1, []map[string]any{})
			}),
		},
		// fetchLibraryInventory guards.
		{
			name: "cumulative_item_cap",
			handler: twoBookLibrariesHandler(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/abs/api/libraries/lib2/items" {
					writeInventoryPage(w, 0, 1, []map[string]any{inventoryBook("lib2_0", "Overflow", true)})
					return
				}
				page, _ := strconv.Atoi(r.URL.Query().Get("page"))
				results := make([]map[string]any, inventoryPageSize)
				for i := range results {
					results[i] = inventoryBook(fmt.Sprintf("l1_%d", page*inventoryPageSize+i), "Ebook", false)
				}
				writeInventoryPage(w, page, maxInventoryItems, results)
			}),
		},
		{
			name: "duplicate_item_across_libraries",
			handler: twoBookLibrariesHandler(func(w http.ResponseWriter, r *http.Request) {
				writeInventoryPage(w, 0, 1, []map[string]any{inventoryBook("shared", "Shared", true)})
			}),
		},
		// inventoryPageItems guards.
		{
			name: "item_invalid_media_type",
			handler: singleItemPageHandler(map[string]any{
				"id": "bad", "mediaType": "secret",
				"media": map[string]any{"metadata": map[string]any{"title": "Bad"}, "numAudioFiles": 1},
			}),
		},
		{
			name:    "item_empty_title",
			handler: singleItemPageHandler(inventoryBook("bad", "", true)),
		},
		{
			name:    "item_whitespace_title",
			handler: singleItemPageHandler(inventoryBook("bad", "   ", true)),
		},
		{
			name: "book_no_audio_fields",
			handler: singleItemPageHandler(inventoryBookWithMedia("shared", map[string]any{
				"metadata": map[string]any{"title": "Shared secret"},
			})),
		},
		{
			name: "book_null_audio_fields",
			handler: singleItemPageHandler(inventoryBookWithMedia("shared", map[string]any{
				"metadata":      map[string]any{"title": "Shared"},
				"audioFiles":    nil,
				"tracks":        nil,
				"numAudioFiles": nil,
				"numTracks":     nil,
				"ebookFile":     nil,
			})),
		},
		{
			name: "book_zero_duration_only",
			handler: singleItemPageHandler(inventoryBookWithMedia("shared", map[string]any{
				"metadata": map[string]any{"title": "Shared"},
				"duration": 0,
			})),
		},
		// validAudioFields guards.
		{
			name: "negative_duration",
			handler: singleItemPageHandler(inventoryBookWithMedia("shared", map[string]any{
				"metadata": map[string]any{"title": "Shared"}, "duration": -1,
			})),
		},
		{
			name: "negative_num_audio_files",
			handler: singleItemPageHandler(inventoryBookWithMedia("shared", map[string]any{
				"metadata": map[string]any{"title": "Shared"}, "numAudioFiles": -1,
			})),
		},
		{
			name: "negative_num_tracks",
			handler: singleItemPageHandler(inventoryBookWithMedia("shared", map[string]any{
				"metadata": map[string]any{"title": "Shared"}, "numTracks": -1,
			})),
		},
		{
			name: "audio_files_null_entry",
			handler: singleItemPageHandler(inventoryBookWithMedia("shared", map[string]any{
				"metadata": map[string]any{"title": "Shared"}, "audioFiles": []any{nil},
			})),
		},
		{
			name: "audio_files_scalar_entry",
			handler: singleItemPageHandler(inventoryBookWithMedia("shared", map[string]any{
				"metadata": map[string]any{"title": "Shared"}, "audioFiles": []any{"secret"},
			})),
		},
		{
			name: "tracks_null_entry",
			handler: singleItemPageHandler(inventoryBookWithMedia("shared", map[string]any{
				"metadata": map[string]any{"title": "Shared"}, "tracks": []any{nil},
			})),
		},
		{
			name: "tracks_scalar_entry",
			handler: singleItemPageHandler(inventoryBookWithMedia("shared", map[string]any{
				"metadata": map[string]any{"title": "Shared"}, "tracks": []any{123},
			})),
		},
		// validIdentity guards.
		{
			name: "mismatched_library_id",
			handler: singleItemPageHandler(map[string]any{
				"id": "shared", "libraryId": "other", "mediaType": "book",
				"media": map[string]any{"metadata": map[string]any{"title": "Shared"}, "numAudioFiles": 1},
			}),
		},
		{
			name:    "missing_item_response",
			handler: singleItemPageHandler(map[string]any{"id": "shared", "libraryId": "books"}),
		},
		{
			name:    "missing_media_object",
			handler: singleItemPageHandler(map[string]any{"id": "shared", "mediaType": "book"}),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setHandler(tc.handler)
			_, err := svc.SyncUser(ctx, fx.alice.ID)
			var upErr *UpstreamError
			if err == nil || !errors.As(err, &upErr) || upErr.Message != "audiobookshelf returned invalid or incomplete inventory" {
				t.Fatalf("expected invalid inventory error, got %v", err)
			}
			if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "alice") {
				t.Fatalf("unredacted error: %v", err)
			}
			assertWorkCount(t, fx.lib, fx.alice.ID, 2)
			assertObservationCount(t, fx.conn, fx.alice.ID, 2)
			if id := assertInventoryShared(t, fx, manual.ID, base, true); id != sharedID {
				t.Fatalf("managed copy ID changed: %s -> %s", sharedID, id)
			}
			assertUnstartedInventory(t, fx, base)
		})
	}
}
