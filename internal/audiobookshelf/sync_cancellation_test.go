package audiobookshelf

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestCombinedSyncCancellation(t *testing.T) {
	t.Parallel()
	wrappedCancel := fmt.Errorf("phase canceled: %w", context.Canceled)
	cases := []struct {
		name         string
		progressErr  error
		inventoryErr error
	}{
		{
			name:         "progress_canceled_inventory_ordinary",
			progressErr:  context.Canceled,
			inventoryErr: errors.New("db failed"),
		},
		{
			name:         "progress_wrapped_canceled_inventory_upstream",
			progressErr:  wrappedCancel,
			inventoryErr: &UpstreamError{Message: "HTTP 500"},
		},
		{
			name:         "progress_wrapped_canceled_inventory_deadline",
			progressErr:  wrappedCancel,
			inventoryErr: context.DeadlineExceeded,
		},
		{
			name:         "progress_ordinary_inventory_canceled",
			progressErr:  errors.New("db failed"),
			inventoryErr: context.Canceled,
		},
		{
			name:         "progress_upstream_inventory_wrapped_canceled",
			progressErr:  &UpstreamError{Message: "HTTP 404"},
			inventoryErr: wrappedCancel,
		},
		{
			name:         "progress_deadline_inventory_wrapped_canceled",
			progressErr:  context.DeadlineExceeded,
			inventoryErr: wrappedCancel,
		},
	}

	deadlineCtx, cancelDeadline := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelDeadline()

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			combined := combineSyncErrors(tc.progressErr, tc.inventoryErr)
			if !errors.Is(combined, context.Canceled) {
				t.Fatalf("combineSyncErrors = %T %v, want context.Canceled", combined, combined)
			}
			if got := classifySyncErr(context.Background(), combined); !errors.Is(got, context.Canceled) {
				t.Fatalf("classifySyncErr(live) = %T %v, want context.Canceled", got, got)
			}
			if got := classifySyncErr(deadlineCtx, combined); !errors.Is(got, context.Canceled) {
				t.Fatalf("classifySyncErr(deadline) = %T %v, want context.Canceled", got, got)
			}
		})
	}
}

type cancelLibrariesTransport struct {
	base http.RoundTripper
}

func (rt cancelLibrariesTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Path == "/api/libraries" {
		return nil, fmt.Errorf("transport canceled: %w", context.Canceled)
	}
	return rt.base.RoundTrip(req)
}

func TestServiceCombinedSyncCancellation(t *testing.T) {
	// Serial: temporarily redirects the global standard logger.
	ctx := context.Background()
	fx := newServiceFixture(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/me":
			fmt.Fprint(w, `{"id":"alice","mediaProgress":[`+
				`{"libraryItemId":"ok1","duration":120,"progress":1,"isFinished":true,"lastUpdate":2000},`+
				`{"libraryItemId":"missing","duration":120,"progress":1,"isFinished":true,"lastUpdate":1000}`+
				`]}`)
		case "/api/items/ok1":
			_ = json.NewEncoder(w).Encode(inventoryBook("ok1", "Committed Before Failure", true))
		case "/api/items/missing":
			http.Error(w, "RAW_SECRET", http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(upstream.Close)

	svc, err := NewService(Config{
		DB:             fx.conn,
		Library:        fx.lib,
		MasterKey:      testMasterKey(t),
		AllowedURLsEnv: upstream.URL,
		HTTPClient:     &http.Client{Transport: cancelLibrariesTransport{base: upstream.Client().Transport}},
		Now:            fx.now,
	})
	if err != nil {
		t.Fatal(err)
	}

	const token = "tok_combined_cancel"
	if _, err := svc.SaveCredentials(ctx, fx.alice.ID, upstream.URL, token); err != nil {
		t.Fatal(err)
	}

	// Partial progress committed during syncProgress must still be reported alongside cancellation.
	persisted, err := svc.syncSnapshot(ctx, fx.alice.ID, upstream.URL, token)
	if !persisted {
		t.Fatal("expected persisted=true to preserve committed partial progress")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("syncSnapshot err = %T %v, want context.Canceled", err, err)
	}

	// SyncUser must classify as context.Canceled and leave prior last_error untouched.
	if err := svc.creds.RecordSyncError(ctx, fx.alice.ID, "prior error"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SyncUser(ctx, fx.alice.ID); !errors.Is(err, context.Canceled) {
		t.Fatalf("SyncUser err = %T %v, want context.Canceled", err, err)
	}
	st, err := svc.Status(ctx, fx.alice.ID)
	if err != nil {
		t.Fatalf("Status err = %v", err)
	}
	if st.LastError != "prior error" {
		t.Fatalf("LastError = %q, want %q", st.LastError, "prior error")
	}

	// Background poll must treat combined cancellation as expected and log nothing.
	var buf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(origOut) })

	svc.pollUser(ctx, fx.alice.ID)
	if buf.Len() != 0 {
		t.Fatalf("expected background sync to treat cancellation as expected, logged: %q", buf.String())
	}
}

func TestServiceRunOnceAndCancellation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fx := newServiceFixture(t)

	var blockMe atomic.Bool
	var meHits atomic.Int32
	enteredMe := make(chan struct{}, 4)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/me":
			meHits.Add(1)
			if blockMe.Load() {
				select {
				case enteredMe <- struct{}{}:
				default:
				}
				<-r.Context().Done()
				return
			}
			_, _ = w.Write([]byte(`{"id":"abs-user","mediaProgress":[]}`))
		case "/api/libraries":
			_, _ = w.Write([]byte(`{"libraries":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(upstream.Close)

	svc, err := NewService(Config{
		DB:             fx.conn,
		Library:        fx.lib,
		MasterKey:      testMasterKey(t),
		AllowedURLsEnv: upstream.URL,
		HTTPClient:     upstream.Client(),
		Now:            fx.now,
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := svc.SaveCredentials(ctx, fx.alice.ID, upstream.URL, "tok_alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SaveCredentials(ctx, fx.bob.ID, upstream.URL, "tok_bob"); err != nil {
		t.Fatal(err)
	}

	svc.RunOnce(ctx)
	if got := meHits.Load(); got != 2 {
		t.Fatalf("meHits after RunOnce = %d, want 2", got)
	}
	for _, uid := range []string{fx.alice.ID, fx.bob.ID} {
		st, err := svc.Status(ctx, uid)
		if err != nil {
			t.Fatalf("Status(%s): %v", uid, err)
		}
		if st.LastSyncAt == nil || *st.LastSyncAt == "" {
			t.Fatalf("expected LastSyncAt to be set for %s after RunOnce", uid)
		}
		if st.LastError != "" {
			t.Fatalf("unexpected LastError for %s: %q", uid, st.LastError)
		}
	}

	// Pre-canceled ctx makes no HTTP requests and persists no sync error.
	meHits.Store(0)
	preCtx, cancelPre := context.WithCancel(ctx)
	cancelPre()
	svc.RunOnce(preCtx)
	if got := meHits.Load(); got != 0 {
		t.Fatalf("meHits with pre-canceled ctx = %d, want 0", got)
	}
	for _, uid := range []string{fx.alice.ID, fx.bob.ID} {
		st, err := svc.Status(ctx, uid)
		if err != nil {
			t.Fatalf("Status(%s): %v", uid, err)
		}
		if st.LastError != "" {
			t.Fatalf("unexpected LastError for %s after pre-canceled RunOnce: %q", uid, st.LastError)
		}
	}

	// Mid-flight HTTP cancellation stops promptly, does not advance to the next user, and persists no error.
	meHits.Store(0)
	blockMe.Store(true)
	midCtx, cancelMid := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.RunOnce(midCtx)
	}()

	select {
	case <-enteredMe:
	case <-time.After(5 * time.Second):
		cancelMid()
		t.Fatal("timed out waiting for RunOnce to enter /api/me")
	}

	cancelMid()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("RunOnce did not exit promptly after context cancellation")
	}

	if got := meHits.Load(); got != 1 {
		t.Fatalf("meHits after mid-flight cancel = %d, want 1 (must not advance to next user)", got)
	}
	for _, uid := range []string{fx.alice.ID, fx.bob.ID} {
		st, err := svc.Status(ctx, uid)
		if err != nil {
			t.Fatalf("Status(%s): %v", uid, err)
		}
		if st.LastError != "" {
			t.Fatalf("unexpected LastError for %s after mid-flight canceled RunOnce: %q", uid, st.LastError)
		}
	}
}
