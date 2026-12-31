package audiobookshelf

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
	svc, err := NewService(Config{DB: fx.conn, Library: fx.lib, MasterKey: testMasterKey(t), AllowedURLsEnv: base})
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
	assertInventoryShared(t, fx, manual.ID, base, false)
	assertBobSharedInventory(t, fx, manual.ID, sharedID, base)
	if err := svc.DeleteCredentials(ctx, fx.bob.ID); err != nil {
		t.Fatal(err)
	}
	assertInventoryShared(t, fx, manual.ID, base, false)
	if _, err := fx.lib.GetWork(ctx, fx.bob.ID, manual.ID); !errors.Is(err, library.ErrNotFound) {
		t.Fatalf("Bob still sees shared work after disconnect: %v", err)
	}
	var remaining int
	if err := fx.conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM copies WHERE id = ?`, sharedID).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("managed copy count after last observation removed = %d (%v)", remaining, err)
	}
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
	if d.Copies[0].OwnerUserID != fx.alice.ID || d.Copies[0].Format != "paperback" || d.Copies[0].AudiobookshelfURL != "" || d.AudiobookshelfURL != "" {
		t.Fatalf("Alice should see only her manual copy: %+v", d)
	}
	return ""
}

func assertBobSharedInventory(t *testing.T, fx *serviceFixture, workID, copyID, base string) {
	t.Helper()
	d, err := fx.lib.GetWork(context.Background(), fx.bob.ID, workID)
	if err != nil || len(d.Copies) != 1 || d.OwnedCopies != 1 || len(d.ReadRuns) != 0 ||
		d.Copies[0].ID != copyID || d.Copies[0].Format != "audiobook" || d.Copies[0].AudiobookshelfURL != base+"/item/shared" {
		t.Fatalf("Bob should retain only his observed managed copy: %+v (%v)", d, err)
	}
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
	svc, err := NewService(Config{DB: fx.conn, Library: fx.lib, MasterKey: testMasterKey(t), AllowedURLsEnv: base})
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
					"results": []map[string]any{inventoryBook("shared", "Shared", true)},
					"total":   1, "page": 0, "limit": inventoryPageSize,
					"collapseseries": true,
				})
			}),
		},
		{
			name: "page_invalid_media_type",
			handler: singleBookLibraryHandler(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"results": []map[string]any{inventoryBook("shared", "Shared", true)},
					"total":   1, "page": 0, "limit": inventoryPageSize,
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

func TestServiceInventoryRefreshesDespiteProgressFailures(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newServiceFixture(t)

	var (
		mu             sync.Mutex
		aliceMe        = `{"id":"alice","mediaProgress":[{"libraryItemId":"shared","duration":120,"progress":1,"isFinished":true}]}`
		aliceInventory = []map[string]any{inventoryBook("shared", "Shared", true), inventoryBook("stale", "Stale", true)}
		inventoryCode  = http.StatusOK
		inventoryCalls int
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/abs/api/me":
			if r.Header.Get("Authorization") == "Bearer bob_secret_tok" {
				fmt.Fprint(w, `{"id":"bob"}`)
				return
			}
			mu.Lock()
			body := aliceMe
			mu.Unlock()
			fmt.Fprint(w, body)
		case "/abs/api/items/shared":
			_ = json.NewEncoder(w).Encode(inventoryBook("shared", "Shared", true))
		case "/abs/api/items/missing":
			http.Error(w, "SECRET_PROGRESS_BODY_DO_NOT_LEAK", http.StatusNotFound)
		case "/abs/api/items/local_fail":
			_ = json.NewEncoder(w).Encode(inventoryBook("local_fail", "Local Fail Book", true))
		case "/abs/api/items/new_run":
			_ = json.NewEncoder(w).Encode(inventoryBook("new_run", "New Progress Book", true))
		case "/abs/api/libraries":
			mu.Lock()
			code := inventoryCode
			if r.Header.Get("Authorization") != "Bearer bob_secret_tok" {
				inventoryCalls++
			}
			mu.Unlock()
			if r.Header.Get("Authorization") != "Bearer bob_secret_tok" && code != http.StatusOK {
				http.Error(w, "SECRET_INVENTORY_BODY_DO_NOT_LEAK", code)
				return
			}
			fmt.Fprint(w, `{"libraries":[{"id":"books","mediaType":"book"}]}`)
		case "/abs/api/libraries/books/items":
			if r.Header.Get("Authorization") == "Bearer bob_secret_tok" {
				writeInventoryPage(w, 0, 1, []map[string]any{inventoryBook("shared", "Shared", true)})
				return
			}
			mu.Lock()
			items := append([]map[string]any(nil), aliceInventory...)
			mu.Unlock()
			writeInventoryPage(w, 0, len(items), items)
		default:
			w.WriteHeader(http.StatusNotFound)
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
	var notifies atomic.Int32
	svc, err := NewService(Config{
		DB: fx.conn, Library: fx.lib, MasterKey: testMasterKey(t), AllowedURLsEnv: base, Now: fx.now,
		OnWorksSynced: func() { notifies.Add(1) },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Stop)
	if _, err := svc.SaveCredentials(ctx, fx.alice.ID, base, "alice_secret_tok"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SaveCredentials(ctx, fx.bob.ID, base, "bob_secret_tok"); err != nil {
		t.Fatal(err)
	}

	// Baseline sync: Alice has Shared (manual + managed + read run) and Stale (managed);
	// Bob also observes Shared's managed copy.
	syncInventoryUser(t, svc, fx.alice.ID)
	syncInventoryUser(t, svc, fx.bob.ID)
	stSeed, err := svc.Status(ctx, fx.alice.ID)
	if err != nil || stSeed.LastSyncAt == nil {
		t.Fatalf("seed status: %+v (%v)", stSeed, err)
	}
	seedSyncAt := *stSeed.LastSyncAt
	sharedID := assertInventoryShared(t, fx, manual.ID, base, true)
	assertObservationCount(t, fx.conn, fx.alice.ID, 2)
	assertObservationCount(t, fx.conn, fx.bob.ID, 1)
	if got := notifies.Load(); got != 1 {
		t.Fatalf("seed notifies = %d, want 1", got)
	}

	// Persistent unavailable progress item (HTTP 404) must not block a valid inventory refresh.
	mu.Lock()
	aliceMe = `{"id":"alice","mediaProgress":[
		{"libraryItemId":"shared","duration":120,"progress":1,"isFinished":true},
		{"libraryItemId":"missing","duration":120,"progress":0.5,"currentTime":60,"isFinished":false}
	]}`
	aliceInventory = []map[string]any{inventoryBook("unstarted", "Unstarted", true)}
	mu.Unlock()
	fx.advance(15 * time.Minute)
	if _, err := svc.SyncUser(ctx, fx.alice.ID); err == nil || strings.Contains(err.Error(), "SECRET_") || strings.Contains(err.Error(), "alice_secret_tok") {
		t.Fatalf("expected redacted 404 sync error, got %v", err)
	}
	stFail, err := svc.Status(ctx, fx.alice.ID)
	if err != nil || stFail.LastSyncAt == nil || *stFail.LastSyncAt != seedSyncAt {
		t.Fatalf("expected LastSyncAt %q retained, got %+v (%v)", seedSyncAt, stFail, err)
	}
	if !strings.Contains(stFail.LastError, "HTTP 404") || strings.Contains(stFail.LastError, "SECRET_") || strings.Contains(stFail.LastError, "alice_secret_tok") {
		t.Fatalf("unexpected LastError: %q", stFail.LastError)
	}
	if got := notifies.Load(); got != 2 {
		t.Fatalf("expected OnWorksSynced wake for committed inventory changes, got %d", got)
	}
	assertUnstartedInventory(t, fx, base)
	// Alice retains her manual copy and reading history; only Bob sees the managed copy.
	assertInventoryShared(t, fx, manual.ID, base, false)
	assertBobSharedInventory(t, fx, manual.ID, sharedID, base)
	assertObservationCount(t, fx.conn, fx.alice.ID, 1)
	assertObservationCount(t, fx.conn, fx.bob.ID, 1)
	staleWorks, n, err := fx.lib.ListWorks(ctx, fx.alice.ID, library.ListFilter{Query: "Stale"})
	if err != nil || n != 0 || len(staleWorks) != 0 {
		t.Fatalf("expected stale work and copy retired, got n=%d works=%+v err=%v", n, staleWorks, err)
	}

	// Failed inventory enumeration still preserves existing managed copies, reports both errors, and avoids waking enrichment.
	mu.Lock()
	inventoryCode = http.StatusInternalServerError
	mu.Unlock()
	fx.advance(15 * time.Minute)
	if _, err := svc.SyncUser(ctx, fx.alice.ID); err == nil || strings.Contains(err.Error(), "SECRET_") || !strings.Contains(err.Error(), "HTTP 404") || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("expected redacted combined 404+500 failure, got %v", err)
	}
	if got := notifies.Load(); got != 2 {
		t.Fatalf("unexpected OnWorksSynced wake when neither phase committed, got %d", got)
	}
	assertUnstartedInventory(t, fx, base)
	assertObservationCount(t, fx.conn, fx.alice.ID, 1)

	// Local progress persistence failure still allows a valid inventory refresh and wakes enrichment.
	if _, err := fx.conn.ExecContext(ctx, `
		CREATE TRIGGER fail_local_progress_insert
		BEFORE INSERT ON read_runs
		BEGIN
			SELECT RAISE(ABORT, 'SECRET_SQLITE_ERROR_DO_NOT_LEAK');
		END;
	`); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	aliceMe = `{"id":"alice","mediaProgress":[
		{"libraryItemId":"shared","duration":120,"progress":1,"isFinished":true},
		{"libraryItemId":"local_fail","duration":120,"progress":0.5,"currentTime":60,"isFinished":false}
	]}`
	aliceInventory = []map[string]any{
		inventoryBook("unstarted", "Unstarted", true),
		inventoryBook("fresh", "Fresh Audiobook", true),
	}
	inventoryCode = http.StatusOK
	mu.Unlock()
	fx.advance(15 * time.Minute)
	if _, err := svc.SyncUser(ctx, fx.alice.ID); err == nil {
		t.Fatal("expected error from local read_runs insert failure")
	}
	stLocal, err := svc.Status(ctx, fx.alice.ID)
	if err != nil || stLocal.LastSyncAt == nil || *stLocal.LastSyncAt != seedSyncAt {
		t.Fatalf("expected LastSyncAt %q retained after local failure, got %+v (%v)", seedSyncAt, stLocal, err)
	}
	if stLocal.LastError == "" || strings.Contains(stLocal.LastError, "SECRET_") || strings.Contains(stLocal.LastError, "alice_secret_tok") {
		t.Fatalf("unexpected redacted LastError after local failure: %q", stLocal.LastError)
	}
	if got := notifies.Load(); got != 3 {
		t.Fatalf("expected OnWorksSynced wake for inventory change during local progress failure, got %d", got)
	}
	assertObservationCount(t, fx.conn, fx.alice.ID, 2)
	if _, err := fx.conn.ExecContext(ctx, `DROP TRIGGER fail_local_progress_insert`); err != nil {
		t.Fatal(err)
	}

	// Progress commit wakes enrichment even when inventory enumeration fails.
	mu.Lock()
	aliceMe = `{"id":"alice","mediaProgress":[
		{"libraryItemId":"shared","duration":120,"progress":1,"isFinished":true},
		{"libraryItemId":"new_run","duration":120,"progress":1,"isFinished":true}
	]}`
	inventoryCode = http.StatusInternalServerError
	mu.Unlock()
	fx.advance(15 * time.Minute)
	if _, err := svc.SyncUser(ctx, fx.alice.ID); err == nil || strings.Contains(err.Error(), "SECRET_") {
		t.Fatalf("expected redacted inventory failure error, got %v", err)
	}
	stInv, err := svc.Status(ctx, fx.alice.ID)
	if err != nil || stInv.LastSyncAt == nil || *stInv.LastSyncAt != seedSyncAt || !strings.Contains(stInv.LastError, "HTTP 500") {
		t.Fatalf("unexpected status after inventory failure: %+v (%v)", stInv, err)
	}
	if got := notifies.Load(); got != 4 {
		t.Fatalf("expected OnWorksSynced wake for committed progress despite inventory failure, got %d", got)
	}
	assertWorkRunState(t, fx.lib, fx.alice.ID, "New Progress Book", "read", "finished", "", 120)
	assertObservationCount(t, fx.conn, fx.alice.ID, 2)
	assertUnstartedInventory(t, fx, base)

	mu.Lock()
	calls := inventoryCalls
	mu.Unlock()
	if calls != 5 {
		t.Fatalf("expected 5 Alice inventory attempts, got %d", calls)
	}
}

func installFailTrigger(t *testing.T, conn *sql.DB, name, table, msg string) {
	t.Helper()
	stmt := fmt.Sprintf(`CREATE TRIGGER %s BEFORE INSERT ON %s BEGIN SELECT RAISE(ABORT, '%s'); END;`, name, table, msg)
	if _, err := conn.ExecContext(context.Background(), stmt); err != nil {
		t.Fatalf("install trigger %s: %v", name, err)
	}
	t.Cleanup(func() {
		_, _ = conn.ExecContext(context.Background(), "DROP TRIGGER IF EXISTS "+name)
	})
}

func TestServiceSyncSnapshotSimultaneousFailures(t *testing.T) {
	t.Parallel()
	const (
		aliceToken = "tok_alice_dual_secret"
		bobToken   = "tok_bob_dual_secret"
		rawProg    = "RAW_PROGRESS_BODY_SECRET"
		rawInv     = "RAW_INVENTORY_BODY_SECRET"
		sqlProg    = "SQLITE_PROGRESS_SECRET"
		sqlInv     = "SQLITE_INVENTORY_SECRET"
	)

	cases := []struct {
		name           string
		progressStatus int
		invStatus      int
		invBlock       bool
		progressLocal  bool
		invLocal       bool
		wantUpstream   bool
		wantContains   []string
	}{
		{
			name:           "upstream_progress_and_upstream_inventory",
			progressStatus: http.StatusNotFound,
			invStatus:      http.StatusInternalServerError,
			wantUpstream:   true,
			wantContains:   []string{"progress sync:", "HTTP 404", "inventory sync:", "HTTP 500"},
		},
		{
			name:           "upstream_progress_and_local_inventory",
			progressStatus: http.StatusNotFound,
			invStatus:      http.StatusOK,
			invLocal:       true,
			wantUpstream:   true,
			wantContains:   []string{"progress sync:", "HTTP 404", "inventory sync failed"},
		},
		{
			name:           "local_progress_and_upstream_inventory",
			progressStatus: http.StatusOK,
			invStatus:      http.StatusInternalServerError,
			progressLocal:  true,
			wantUpstream:   true,
			wantContains:   []string{"progress sync failed", "inventory sync:", "HTTP 500"},
		},
		{
			name:           "local_progress_and_local_inventory",
			progressStatus: http.StatusOK,
			invStatus:      http.StatusOK,
			progressLocal:  true,
			invLocal:       true,
			wantUpstream:   false,
			wantContains:   []string{"progress sync failed", "inventory sync failed"},
		},
		{
			name:           "upstream_progress_and_inventory_deadline",
			progressStatus: http.StatusNotFound,
			invBlock:       true,
			wantUpstream:   true,
			wantContains:   []string{"progress sync:", "HTTP 404", "inventory sync:", "timed out"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			fx := newServiceFixture(t)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") == "Bearer "+bobToken {
					switch r.URL.Path {
					case "/api/me":
						fmt.Fprint(w, `{"id":"bob","mediaProgress":[]}`)
					case "/api/libraries":
						fmt.Fprint(w, `{"libraries":[]}`)
					default:
						w.WriteHeader(http.StatusNotFound)
					}
					return
				}
				switch r.URL.Path {
				case "/api/me":
					fmt.Fprint(w, `{"id":"alice","mediaProgress":[{"libraryItemId":"item1","duration":120,"progress":1,"isFinished":true}]}`)
				case "/api/items/item1":
					if tc.progressStatus != http.StatusOK {
						http.Error(w, rawProg, tc.progressStatus)
						return
					}
					_ = json.NewEncoder(w).Encode(inventoryBook("item1", "Progress Book", true))
				case "/api/libraries":
					if tc.invBlock {
						<-r.Context().Done()
						return
					}
					if tc.invStatus != http.StatusOK {
						http.Error(w, rawInv, tc.invStatus)
						return
					}
					fmt.Fprint(w, `{"libraries":[{"id":"books","mediaType":"book"}]}`)
				case "/api/libraries/books/items":
					writeInventoryPage(w, 0, 1, []map[string]any{inventoryBook("inv1", "Inventory Book", true)})
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(upstream.Close)

			syncTimeout := 2 * time.Second
			if tc.invBlock {
				syncTimeout = 80 * time.Millisecond
			}
			svc, err := NewService(Config{
				DB: fx.conn, Library: fx.lib, MasterKey: testMasterKey(t), AllowedURLsEnv: upstream.URL,
				SyncTimeout: syncTimeout, Now: fx.now,
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(svc.Stop)
			if _, err := svc.SaveCredentials(ctx, fx.alice.ID, upstream.URL, aliceToken); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.SaveCredentials(ctx, fx.bob.ID, upstream.URL, bobToken); err != nil {
				t.Fatal(err)
			}
			syncInventoryUser(t, svc, fx.bob.ID)

			if tc.progressLocal {
				installFailTrigger(t, fx.conn, "fail_dual_progress", "read_runs", sqlProg)
			}
			if tc.invLocal {
				installFailTrigger(t, fx.conn, "fail_dual_inventory", "audiobookshelf_copy_observations", sqlInv)
			}

			_, err = svc.SyncUser(ctx, fx.alice.ID)
			if err == nil {
				t.Fatal("expected combined sync error, got nil")
			}
			var upErr *UpstreamError
			if gotUpstream := errors.As(err, &upErr); gotUpstream != tc.wantUpstream {
				t.Fatalf("errors.As(*UpstreamError) = %v, want %v (err=%T %v)", gotUpstream, tc.wantUpstream, err, err)
			}
			if !tc.wantUpstream {
				var safeErr *SafeError
				if !errors.As(err, &safeErr) {
					t.Fatalf("expected *SafeError for local-only failures, got %T %v", err, err)
				}
			}

			stAlice, errSt := svc.Status(ctx, fx.alice.ID)
			if errSt != nil {
				t.Fatalf("alice status: %v", errSt)
			}
			stBob, errBob := svc.Status(ctx, fx.bob.ID)
			if errBob != nil {
				t.Fatalf("bob status: %v", errBob)
			}
			if stBob.LastError != "" {
				t.Fatalf("bob last_error polluted by alice failure: %q", stBob.LastError)
			}

			for label, got := range map[string]string{"err": err.Error(), "last_error": stAlice.LastError} {
				for _, want := range tc.wantContains {
					if !strings.Contains(got, want) {
						t.Fatalf("%s %q missing %q", label, got, want)
					}
				}
				for _, secret := range []string{aliceToken, bobToken, rawProg, rawInv, sqlProg, sqlInv} {
					if strings.Contains(got, secret) {
						t.Fatalf("%s leaked secret %q: %q", label, secret, got)
					}
				}
			}
		})
	}
}

func TestServicePollUserLogsCombinedFailures(t *testing.T) {
	// Serial: temporarily redirects the global standard logger.
	ctx := context.Background()
	fx := newServiceFixture(t)
	const (
		aliceToken = "tok_poll_log_secret"
		rawProg    = "RAW_POLL_PROGRESS_SECRET"
		rawInv     = "RAW_POLL_INVENTORY_SECRET"
	)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/me":
			fmt.Fprint(w, `{"id":"alice","mediaProgress":[{"libraryItemId":"missing","duration":120,"progress":1,"isFinished":true}]}`)
		case "/api/items/missing":
			http.Error(w, rawProg, http.StatusNotFound)
		case "/api/libraries":
			http.Error(w, rawInv, http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(upstream.Close)

	svc, err := NewService(Config{
		DB: fx.conn, Library: fx.lib, MasterKey: testMasterKey(t), AllowedURLsEnv: upstream.URL, Now: fx.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Stop)
	if _, err := svc.SaveCredentials(ctx, fx.alice.ID, upstream.URL, aliceToken); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(origOut) })

	svc.pollUser(ctx, fx.alice.ID)

	logged := buf.String()
	for _, want := range []string{"progress sync:", "HTTP 404", "inventory sync:", "HTTP 500"} {
		if !strings.Contains(logged, want) {
			t.Fatalf("background log %q missing %q", logged, want)
		}
	}
	for _, secret := range []string{aliceToken, rawProg, rawInv} {
		if strings.Contains(logged, secret) {
			t.Fatalf("background log leaked secret %q: %q", secret, logged)
		}
	}
}

type postProgressErrCtx struct {
	context.Context
	errVal error
	fired  atomic.Bool
}

func (c *postProgressErrCtx) Err() error {
	if c.fired.Load() {
		return c.errVal
	}
	var pcs [4]uintptr
	n := runtime.Callers(2, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	for {
		f, more := frames.Next()
		if strings.HasSuffix(f.Function, ".(*Service).syncSnapshot") {
			c.fired.Store(true)
			return c.errVal
		}
		if !more {
			break
		}
	}
	return c.Context.Err()
}

func TestServiceSyncSnapshotPostProgressContextDone(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		cancelErr error
	}{
		{name: "deadline_exceeded", cancelErr: context.DeadlineExceeded},
		{name: "canceled", cancelErr: context.Canceled},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			fx := newServiceFixture(t)
			var (
				meCalls   atomic.Int32
				invCalls  atomic.Int32
				invAction func(context.Context)
			)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/me":
					meCalls.Add(1)
					fmt.Fprint(w, `{"id":"alice","mediaProgress":[]}`)
				case "/api/libraries":
					invCalls.Add(1)
					if invAction != nil {
						invAction(r.Context())
						return
					}
					fmt.Fprint(w, `{"libraries":[]}`)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(upstream.Close)

			svc, err := NewService(Config{
				DB: fx.conn, Library: fx.lib, MasterKey: testMasterKey(t), AllowedURLsEnv: upstream.URL, Now: fx.now,
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(svc.Stop)
			if _, err := svc.SaveCredentials(ctx, fx.alice.ID, upstream.URL, "tok_post_progress"); err != nil {
				t.Fatal(err)
			}

			// Verify syncSnapshot returns the context error (never nil) strictly after syncProgress
			// returns nil and before syncInventory starts.
			syncCtx := &postProgressErrCtx{Context: ctx, errVal: tc.cancelErr}
			_, err = svc.syncSnapshot(syncCtx, fx.alice.ID, upstream.URL, "tok_post_progress")
			if !errors.Is(err, tc.cancelErr) {
				t.Fatalf("syncSnapshot err = %v, want %v", err, tc.cancelErr)
			}
			if meCalls.Load() != 1 || invCalls.Load() != 0 {
				t.Fatalf("syncSnapshot calls: me=%d inv=%d, want me=1 inv=0", meCalls.Load(), invCalls.Load())
			}

			// Also verify syncUser's error classification and last_error behavior:
			// deadline persists last_error, cancellation skips last_error.
			if tc.cancelErr == context.DeadlineExceeded {
				svcDeadline, err := NewService(Config{
					DB: fx.conn, Library: fx.lib, MasterKey: testMasterKey(t), AllowedURLsEnv: upstream.URL,
					SyncTimeout: 100 * time.Millisecond, Now: fx.now,
				})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(svcDeadline.Stop)
				invAction = func(rctx context.Context) { <-rctx.Done() }
				_, err = svcDeadline.SyncUser(ctx, fx.alice.ID)
				var upErr *UpstreamError
				if !errors.As(err, &upErr) || !strings.Contains(upErr.Message, "timed out") {
					t.Fatalf("SyncUser deadline err = %T %v, want timeout *UpstreamError", err, err)
				}
				st, errSt := svcDeadline.Status(ctx, fx.alice.ID)
				if errSt != nil || !strings.Contains(st.LastError, "timed out") {
					t.Fatalf("expected timeout persisted in last_error, got %+v (err=%v)", st, errSt)
				}
			} else {
				if err := svc.creds.RecordSyncError(ctx, fx.alice.ID, "prior error"); err != nil {
					t.Fatal(err)
				}
				reqCtx, reqCancel := context.WithCancel(ctx)
				defer reqCancel()
				invAction = func(context.Context) { reqCancel() }
				_, err = svc.SyncUser(reqCtx, fx.alice.ID)
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("SyncUser cancel err = %v, want context.Canceled", err)
				}
				st, errSt := svc.Status(ctx, fx.alice.ID)
				if errSt != nil || st.LastError != "prior error" {
					t.Fatalf("expected cancellation to skip last_error update, got %+v (err=%v)", st, errSt)
				}
			}
		})
	}
}

func TestCombineSyncErrorsDeadlineAndCancellation(t *testing.T) {
	t.Parallel()
	const sqlProg = "SQLITE_PROGRESS_SECRET"
	progErr := errors.New("upsert audiobook run: " + sqlProg)
	invErr := sql.ErrTxDone

	combined := combineSyncErrors(progErr, invErr)
	var safeErr *SafeError
	var upErr *UpstreamError
	if got := classifySyncErr(context.Background(), combined); !errors.As(got, &safeErr) || errors.As(got, &upErr) {
		t.Fatalf("expected *SafeError with live context, got %T %v", got, got)
	}

	// Expired syncCtx with non-context DB phase errors must classify as timeout *UpstreamError (HTTP 502)
	// while preserving both redacted phase messages.
	deadlineCtx, cancelDeadline := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelDeadline()

	promoted := classifySyncErr(deadlineCtx, combined)
	if !errors.As(promoted, &upErr) {
		t.Fatalf("expected *UpstreamError for deadline-expired combined DB errors, got %T %v", promoted, promoted)
	}
	for _, want := range []string{"progress sync failed", "inventory sync failed", "timed out"} {
		if !strings.Contains(upErr.Message, want) {
			t.Fatalf("combined timeout message %q missing %q", upErr.Message, want)
		}
	}
	for _, secret := range []string{sqlProg, sql.ErrTxDone.Error()} {
		if strings.Contains(upErr.Message, secret) {
			t.Fatalf("combined timeout message leaked %q: %q", secret, upErr.Message)
		}
	}

	// Cancellation still takes precedence over both combined DB errors and deadline promotion.
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := classifySyncErr(cancelCtx, combined); !errors.Is(got, context.Canceled) {
		t.Fatalf("classifySyncErr(canceled) = %v, want context.Canceled", got)
	}
}

type wantSeriesRef struct {
	name  string
	pos   *float64
	label string
}

func assertWorkSeries(t *testing.T, lib *library.Store, userID, workID string, want []wantSeriesRef) {
	t.Helper()
	w, err := lib.GetWork(context.Background(), userID, workID)
	if err != nil {
		t.Fatalf("get work %s: %v", workID, err)
	}
	if len(w.Series) != len(want) {
		t.Fatalf("work %s series = %+v, want %+v", workID, w.Series, want)
	}
	for i, exp := range want {
		got := w.Series[i]
		if got.Name != exp.name || got.PositionLabel != exp.label {
			t.Fatalf("work %s series[%d] = %+v, want %+v", workID, i, got, exp)
		}
		if (got.Position == nil) != (exp.pos == nil) || (exp.pos != nil && *got.Position != *exp.pos) {
			t.Fatalf("work %s series[%d].Position = %v, want %v", workID, i, got.Position, exp.pos)
		}
	}
}

func TestServiceInventorySeriesIngestionBackfillAndOverrides(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newServiceFixture(t)

	var (
		mu       sync.Mutex
		invItems []map[string]any
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/abs/api/me":
			_, _ = w.Write([]byte(`{"id":"alice","mediaProgress":[]}`))
		case "/abs/api/libraries":
			_, _ = w.Write([]byte(`{"libraries":[{"id":"books","mediaType":"book"}]}`))
		case "/abs/api/libraries/books/items":
			mu.Lock()
			items := append([]map[string]any(nil), invItems...)
			mu.Unlock()
			writeInventoryPage(w, 0, len(items), items)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(upstream.Close)
	base := upstream.URL + "/abs"

	edited, err := fx.lib.CreateWork(ctx, fx.alice.ID, library.CreateWorkInput{Title: "Edited", ASIN: "B201"})
	if err != nil {
		t.Fatal(err)
	}
	manualName := "Manual Series"
	if _, err := fx.lib.UpdateWork(ctx, fx.alice.ID, edited.ID, library.UpdateWorkInput{SeriesName: &manualName, SeriesPosition: testFloatPtr(9)}); err != nil {
		t.Fatal(err)
	}
	cleared, err := fx.lib.CreateWork(ctx, fx.alice.ID, library.CreateWorkInput{Title: "Cleared", ASIN: "B202"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.lib.UpdateWork(ctx, fx.alice.ID, cleared.ID, library.UpdateWorkInput{ClearSeries: true}); err != nil {
		t.Fatal(err)
	}

	var notifies atomic.Int32
	svc, err := NewService(Config{
		DB: fx.conn, Library: fx.lib, MasterKey: testMasterKey(t), AllowedURLsEnv: base, Now: fx.now,
		OnWorksSynced: func() { notifies.Add(1) },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Stop)
	if _, err := svc.SaveCredentials(ctx, fx.alice.ID, base, "alice_series_tok"); err != nil {
		t.Fatal(err)
	}

	makeItem := func(id, title, asin string, extra map[string]any) map[string]any {
		meta := map[string]any{"title": title, "authorName": "Author", "asin": asin}
		for k, v := range extra {
			meta[k] = v
		}
		return inventoryBookWithMedia(id, map[string]any{"metadata": meta, "numAudioFiles": 1})
	}

	// Pass 1: minified seriesName on new item, no series on backfill item, overrides respected.
	mu.Lock()
	invItems = []map[string]any{
		makeItem("li_min", "Minified Book", "B200", map[string]any{"seriesName": "Saga #2.5, Cycle #1-3, Standalone"}),
		makeItem("li_backfill", "Backfill Book", "B203", nil),
		makeItem("li_edited", "Edited", "B201", map[string]any{"seriesName": "Ignored #1"}),
		makeItem("li_cleared", "Cleared", "B202", map[string]any{"seriesName": "Ignored #1"}),
	}
	mu.Unlock()
	syncInventoryUser(t, svc, fx.alice.ID)
	if got := notifies.Load(); got != 1 {
		t.Fatalf("pass 1 notifies = %d, want 1", got)
	}

	findID := func(title string) string {
		found, _, err := fx.lib.ListWorks(ctx, fx.alice.ID, library.ListFilter{Query: title})
		if err != nil || len(found) != 1 {
			t.Fatalf("find %q: %+v (%v)", title, found, err)
		}
		return found[0].ID
	}
	minID, backfillID := findID("Minified Book"), findID("Backfill Book")
	assertWorkSeries(t, fx.lib, fx.alice.ID, minID, []wantSeriesRef{
		{name: "Cycle", label: "1-3"},
		{name: "Saga", pos: testFloatPtr(2.5), label: "2.5"},
		{name: "Standalone"},
	})
	assertWorkSeries(t, fx.lib, fx.alice.ID, backfillID, nil)
	assertWorkSeries(t, fx.lib, fx.alice.ID, edited.ID, []wantSeriesRef{{name: "Manual Series", pos: testFloatPtr(9), label: "9"}})
	assertWorkSeries(t, fx.lib, fx.alice.ID, cleared.ID, nil)

	// Malformed series shape fails cleanly with sanitized *UpstreamError and preserves state.
	mu.Lock()
	invItems = []map[string]any{
		makeItem("li_bad", "Bad Book", "B204", map[string]any{"series": "SECRET_MALFORMED_SERIES"}),
	}
	mu.Unlock()
	fx.advance(5 * time.Minute)
	_, err = svc.SyncUser(ctx, fx.alice.ID)
	var upErr *UpstreamError
	if !errors.As(err, &upErr) || strings.Contains(err.Error(), "SECRET_MALFORMED_SERIES") || strings.Contains(err.Error(), "alice_series_tok") {
		t.Fatalf("expected sanitized *UpstreamError for malformed inventory series, got %T %v", err, err)
	}
	assertWorkSeries(t, fx.lib, fx.alice.ID, backfillID, nil)
	if got := notifies.Load(); got != 1 {
		t.Fatalf("malformed pass notifies = %d, want 1", got)
	}

	// Pass 2: already-observed item gains seriesName -> backfilled and wakes OnWorksSynced once.
	mu.Lock()
	invItems = []map[string]any{
		makeItem("li_min", "Minified Book", "B200", map[string]any{"seriesName": "Saga #2.5, Cycle #1-3, Standalone"}),
		makeItem("li_backfill", "Backfill Book", "B203", map[string]any{"seriesName": "Cosmere #4, Archive #Book 1"}),
		makeItem("li_edited", "Edited", "B201", map[string]any{"seriesName": "Ignored #1"}),
		makeItem("li_cleared", "Cleared", "B202", map[string]any{"seriesName": "Ignored #1"}),
	}
	mu.Unlock()
	fx.advance(5 * time.Minute)
	syncInventoryUser(t, svc, fx.alice.ID)
	if got := notifies.Load(); got != 2 {
		t.Fatalf("backfill pass notifies = %d, want 2", got)
	}
	assertWorkSeries(t, fx.lib, fx.alice.ID, backfillID, []wantSeriesRef{
		{name: "Archive", label: "Book 1"},
		{name: "Cosmere", pos: testFloatPtr(4), label: "4"},
	})

	// Pass 3: repeated unchanged sync is idempotent with zero spurious OnWorksSynced wakes.
	fx.advance(5 * time.Minute)
	syncInventoryUser(t, svc, fx.alice.ID)
	if got := notifies.Load(); got != 2 {
		t.Fatalf("repeat pass notifies = %d, want 2", got)
	}
	assertWorkSeries(t, fx.lib, fx.alice.ID, edited.ID, []wantSeriesRef{{name: "Manual Series", pos: testFloatPtr(9), label: "9"}})
	assertWorkSeries(t, fx.lib, fx.alice.ID, cleared.ID, nil)
}

// An upstream remove on page 0 plus an add sorting after the old end, landing
// between page requests, keeps totals and page lengths unchanged but shifts
// a100 from page 1 onto page 0 after page 0 was read.
func TestServiceInventoryRejectsShiftedPageBoundary(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newServiceFixture(t)

	var mu sync.Mutex
	ids := make([]string, inventoryPageSize+1)
	for i := range ids {
		ids[i] = fmt.Sprintf("a%03d", i)
	}
	shiftPending := false
	pages := singleBookLibraryHandler(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		end := min(len(ids), (page+1)*inventoryPageSize)
		results := []map[string]any{}
		for _, id := range ids[page*inventoryPageSize : end] {
			results = append(results, inventoryBook(id, "Book "+id, true))
		}
		writeInventoryPage(w, page, len(ids), results)
		if shiftPending && page == 0 {
			shiftPending = false
			ids = append(append(ids[:5:5], ids[6:]...), "z999")
		}
	})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/abs/api/me" {
			fmt.Fprint(w, `{"id":"alice"}`)
			return
		}
		pages(w, r)
	}))
	t.Cleanup(upstream.Close)
	base := upstream.URL + "/abs"

	svc, err := NewService(Config{DB: fx.conn, Library: fx.lib, MasterKey: testMasterKey(t), AllowedURLsEnv: base})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Stop)
	if _, err := svc.SaveCredentials(ctx, fx.alice.ID, base, "alice"); err != nil {
		t.Fatal(err)
	}
	syncInventoryUser(t, svc, fx.alice.ID)
	assertObservationCount(t, fx.conn, fx.alice.ID, inventoryPageSize+1)

	mu.Lock()
	shiftPending = true
	mu.Unlock()
	_, err = svc.SyncUser(ctx, fx.alice.ID)
	var upErr *UpstreamError
	if !errors.As(err, &upErr) || upErr.Message != "audiobookshelf returned invalid or incomplete inventory" {
		t.Fatalf("shifted snapshot: expected invalid inventory error, got %v", err)
	}
	assertObservationCount(t, fx.conn, fx.alice.ID, inventoryPageSize+1)
	var kept int
	if err := fx.conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM copies c JOIN audiobookshelf_copy_observations o ON o.copy_id = c.id
		WHERE o.user_id = ? AND c.audiobookshelf_url = ?`, fx.alice.ID, base+"/item/a100").Scan(&kept); err != nil || kept != 1 {
		t.Fatalf("a100 managed copy observations = %d (%v)", kept, err)
	}

	// Once upstream is stable again the new snapshot syncs normally.
	syncInventoryUser(t, svc, fx.alice.ID)
	assertObservationCount(t, fx.conn, fx.alice.ID, inventoryPageSize+1)
}
