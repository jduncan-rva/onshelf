package audiobookshelf

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/library"
)

func TestServiceSyncSkipsNewWorksAtCap(t *testing.T) {
	t.Parallel()
	fx, svc, buf, mockURL := newCappedService(t, func(w http.ResponseWriter, r *http.Request) bool {
		// Piranesi is new in both progress and inventory, so both phases deny it.
		switch r.URL.Path {
		case "/abs/api/libraries":
			_, _ = w.Write([]byte(`{"libraries":[{"id":"books","mediaType":"book"}]}`))
		case "/abs/api/libraries/books/items":
			writeInventoryPage(w, 0, 1, []map[string]any{inventoryBook("li_new", "Piranesi", true)})
		default:
			return false
		}
		return true
	})
	ctx := context.Background()
	_, err := svc.SyncUser(ctx, fx.alice.ID)
	if !errors.Is(err, library.ErrWorkLimit) {
		t.Fatalf("sync err = %v, want ErrWorkLimit", err)
	}
	st, err := svc.Status(ctx, fx.alice.ID)
	if err != nil || st.LastError != "family work limit reached" {
		t.Fatalf("status = %+v err=%v", st, err)
	}
	assertWorkCount(t, fx.lib, fx.alice.ID, 1)
	works, _, err := fx.lib.ListWorks(ctx, fx.alice.ID, library.ListFilter{})
	if err != nil || len(works) != 1 {
		t.Fatalf("list works: %v (%d)", err, len(works))
	}
	assertSyncedHailMaryReading(t, fx.lib, fx.alice.ID, works[0].ID)
	assertAuditOnce(t, buf, mockURL)
}

func TestServiceSyncKeepsCapStatusWhenInventoryFails(t *testing.T) {
	t.Parallel()
	fx, svc, buf, mockURL := newCappedService(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/abs/api/libraries" {
			w.WriteHeader(http.StatusInternalServerError)
			return true
		}
		return false
	})
	ctx := context.Background()
	if _, err := svc.SyncUser(ctx, fx.alice.ID); err == nil {
		t.Fatal("expected sync error")
	}
	st, err := svc.Status(ctx, fx.alice.ID)
	if err != nil || !strings.Contains(st.LastError, "progress sync: family work limit reached") || !strings.Contains(st.LastError, "inventory sync") {
		t.Fatalf("status = %+v err=%v", st, err)
	}
	assertAuditOnce(t, buf, mockURL)
}

// newCappedService seeds Hail Mary, caps the family at one work, and returns a
// linked service whose upstream is the snapshot mock, optionally intercepted.
func newCappedService(t *testing.T, intercept func(http.ResponseWriter, *http.Request) bool) (*serviceFixture, *Service, *bytes.Buffer, string) {
	t.Helper()
	ctx := context.Background()
	fx := newServiceFixture(t)
	mock := startMockSnapshotServer(t)
	upstream := mock.srv.URL
	if intercept != nil {
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !intercept(w, r) {
				mock.handle(w, r)
			}
		}))
		t.Cleanup(proxy.Close)
		upstream = proxy.URL
	}
	if _, err := fx.lib.CreateWork(ctx, fx.alice.ID, library.CreateWorkInput{
		Title: "Project Hail Mary", Authors: []string{"Andy Weir"}, ISBN: "9780593135204", Format: "hardcover", Owned: true,
	}); err != nil {
		t.Fatalf("seed work: %v", err)
	}
	fx.lib.SetMaxWorks(1)

	buf := &bytes.Buffer{}
	svc, err := NewService(Config{
		DB: fx.conn, Library: fx.lib, MasterKey: testMasterKey(t),
		FamilyID: testFamilyID, AllowedURLsEnv: upstream + "/abs/", Now: fx.now,
		AuditLogger: slog.New(slog.NewJSONHandler(buf, nil)),
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	t.Cleanup(svc.Stop)
	if _, err := svc.SaveCredentials(ctx, fx.alice.ID, upstream+"/abs", "tok_v1"); err != nil {
		t.Fatalf("save credentials: %v", err)
	}
	return fx, svc, buf, upstream
}

const testFamilyID = "0123456789abcdef0123456789abcdef"

func assertAuditOnce(t *testing.T, buf *bytes.Buffer, upstream string) {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("audit records = %d, want 1: %q", len(lines), buf.String())
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"msg": "audit", "event": "family_limit", "outcome": "denied", "limit": "works", "max": float64(1), "family_id": testFamilyID}
	for k, v := range want {
		if rec[k] != v {
			t.Fatalf("audit %s = %v, want %v (%v)", k, rec[k], v, rec)
		}
	}
	if len(rec) != len(want)+2 { // time, level
		t.Fatalf("unexpected audit fields: %v", rec)
	}
	if strings.Contains(buf.String(), "Piranesi") || strings.Contains(buf.String(), upstream) {
		t.Fatalf("audit leaks data: %q", buf.String())
	}
}
