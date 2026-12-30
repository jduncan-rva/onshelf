package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/api"
	"github.com/jduncan-rva/onshelf/internal/audiobookshelf"
	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/db"
	"github.com/jduncan-rva/onshelf/internal/library"
	"github.com/jduncan-rva/onshelf/internal/llm"
	"github.com/jduncan-rva/onshelf/internal/metadata"
	"github.com/jduncan-rva/onshelf/internal/openwarnings"
	"github.com/jduncan-rva/onshelf/internal/secretkey"
	"github.com/jduncan-rva/onshelf/internal/tenant"
)

const tenantSetup = `{"email":"admin@example.test","display_name":"Admin","password":"password123"}`

// publishTestFamily publishes an active family under a unique owner email so
// fixtures never collide on routes.
func publishTestFamily(ctx context.Context, c *db.Control, name string) (db.Family, error) {
	id := db.NewID()
	return c.PublishFamily(ctx, id, name, id+"@example.test", "owner-"+id)
}

func serveTestKey(t *testing.T) *secretkey.MasterKey {
	t.Helper()
	key, err := loadMasterKey(func(name string) string {
		if name == "ONSHELF_MASTER_KEY_BASE64" {
			return base64.StdEncoding.EncodeToString(make([]byte, 32))
		}
		return ""
	})
	mustServe(t, err)
	return key
}

func mustServe(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func startTenantTest(t *testing.T, dir string, key *secretkey.MasterKey, cfg serveConfig) *tenantServe {
	t.Helper()
	app, err := newTenantServe(t.Context(), dir, key, cfg)
	mustServe(t, err)
	t.Cleanup(func() { mustServe(t, app.Close()) })
	return app
}

func tenantRequest(t *testing.T, app *tenantServe, status int, method, path, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, "/api/v1"+path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	app.ServeHTTP(w, req)
	if w.Code != status {
		t.Fatalf("%s %s: got %d want %d: %s", method, path, w.Code, status, w.Body)
	}
	return w
}

func tenantAdmin(t *testing.T, app *tenantServe) (auth.User, *http.Cookie) {
	t.Helper()
	w := tenantRequest(t, app, http.StatusCreated, "POST", "/auth/setup", tenantSetup, nil)
	var payload struct{ User auth.User }
	mustServe(t, json.Unmarshal(w.Body.Bytes(), &payload))
	for _, cookie := range w.Result().Cookies() {
		if cookie.Name == auth.SessionCookieName {
			return payload.User, cookie
		}
	}
	t.Fatalf("setup did not issue a session: %s", w.Body)
	return auth.User{}, nil
}

func TestServeTenantSetupRestart(t *testing.T) {
	t.Parallel()
	dir, key := t.TempDir(), serveTestKey(t)
	cfg := serveConfig{
		router:       api.TenantRouterConfig{CookieSecure: true},
		poolCapacity: defaultTenantPoolCapacity,
		metadata:     metadata.Config{Disabled: true},
		openWarnings: openwarnings.Config{Disabled: true},
	}
	app := startTenantTest(t, dir, key, cfg)
	tenantRequest(t, app, http.StatusOK, "GET", "/health", "", nil)
	status := tenantRequest(t, app, http.StatusOK, "GET", "/auth/status", "", nil)
	if !strings.Contains(status.Body.String(), `"needs_setup":true`) {
		t.Fatalf("fresh auth status: %s", status.Body)
	}
	entries, err := os.ReadDir(filepath.Join(dir, "families"))
	mustServe(t, err)
	if len(entries) != 0 {
		t.Fatalf("health/status opened family storage: %v", entries)
	}
	user, cookie := tenantAdmin(t, app)
	familyID, ok := auth.SessionFamilyID(cookie.Value)
	if !ok || !cookie.Secure {
		t.Fatalf("setup did not issue a secure family session")
	}
	for _, name := range []string{"control.db", filepath.Join("families", familyID, "onshelf.db"), filepath.Join("families", familyID, "covers")} {
		_, err := os.Stat(filepath.Join(dir, name))
		mustServe(t, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "onshelf.db")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("serve must not create onshelf.db at the old path: %v", err)
	}
	mustServe(t, app.Close())
	app = startTenantTest(t, dir, key, cfg)
	restarted := tenantRequest(t, app, http.StatusOK, "GET", "/auth/status", "", cookie)
	if !strings.Contains(restarted.Body.String(), `"authenticated":true`) || !strings.Contains(restarted.Body.String(), user.ID) {
		t.Fatalf("session did not survive restart: %s", restarted.Body)
	}
	tenantRequest(t, app, http.StatusOK, "POST", "/auth/login", `{"email":"admin@example.test","password":"password123"}`, nil)
}

func TestServeTenantPoolCapacity(t *testing.T) {
	t.Parallel()
	app := startTenantTest(t, t.TempDir(), serveTestKey(t), serveConfig{poolCapacity: 1, openWarnings: openwarnings.Config{Disabled: true}})
	occupied, err := app.pool.Acquire(db.NewID())
	mustServe(t, err)
	t.Cleanup(func() { mustServe(t, occupied.Release()) })
	_, err = app.pool.Acquire(db.NewID())
	if !errors.Is(err, tenant.ErrFull) {
		t.Fatalf("capacity-one pool should reject a second live handle, got %v", err)
	}
	mustServe(t, occupied.Release())
	_, cookie := tenantAdmin(t, app)
	tenantRequest(t, app, http.StatusOK, "GET", "/works", "", cookie)
	mustServe(t, app.Close())

	for _, capacity := range []int{0, -1} {
		_, err := newTenantServe(t.Context(), t.TempDir(), serveTestKey(t), serveConfig{
			poolCapacity: capacity,
			openWarnings: openwarnings.Config{Disabled: true},
		})
		if err == nil {
			t.Fatalf("newTenantServe accepted non-positive poolCapacity %d", capacity)
		}
	}
}

func TestServeTenantPassesAndWake(t *testing.T) {
	t.Parallel()
	dir, key := t.TempDir(), serveTestKey(t)
	first := startTenantTest(t, dir, key, serveConfig{poolCapacity: defaultTenantPoolCapacity, openWarnings: openwarnings.Config{Disabled: true}})
	user, cookie := tenantAdmin(t, first)
	familyID, _ := auth.SessionFamilyID(cookie.Value)
	mustServe(t, first.Close())

	var polls atomic.Int32
	blocked := make(chan struct{})
	canceled := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/me":
			if r.Header.Get("Authorization") != "Bearer example-abs-token" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			if polls.Add(1) == 2 {
				close(blocked)
				<-r.Context().Done()
				close(canceled)
				return
			}
			_, _ = io.WriteString(w, `{"id":"reader","mediaProgress":[]}`)
		case "/api/libraries":
			_, _ = io.WriteString(w, `{"libraries":[]}`)
		case "/embeddings":
			_, _ = io.WriteString(w, `{"data":[{"index":0,"embedding":[1,2]}]}`)
		default:
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(upstream.Close)
	workID := seedTenantWork(t, dir, key, familyID, user.ID, upstream.URL)
	app := startTenantTest(t, dir, key, serveConfig{
		poolCapacity: defaultTenantPoolCapacity,
		metadata:     metadata.Config{OpenLibraryBase: upstream.URL, HTTPClient: upstream.Client()},
		openWarnings: openwarnings.Config{Disabled: true},
		abs:          audiobookshelf.Config{AllowedURLsEnv: upstream.URL, HTTPClient: upstream.Client()},
	})
	awaitStartupPass(t, app, familyID, user.ID, workID, upstream.URL)

	tenantRequest(t, app, http.StatusAccepted, "POST", "/discover/refresh", "", cookie)
	awaitServeEvent(t, blocked, "refresh did not wake a leased pass")
	mustServe(t, app.Close())
	awaitServeEvent(t, canceled, "shutdown did not cancel the in-flight ABS poll")
}

func seedTenantWork(t *testing.T, dir string, key *secretkey.MasterKey, familyID, userID, url string) string {
	t.Helper()
	ctx := t.Context()
	conn, err := db.Open(filepath.Join(dir, "families", familyID, "onshelf.db"))
	mustServe(t, err)
	defer func() { mustServe(t, conn.Close()) }()
	lib := library.NewStore(conn, "")
	lib.SetLLMEnabledLookup(llm.EnabledTx)
	settings, err := llm.NewFamilyStore(conn, familyID, key)
	mustServe(t, err)
	_, err = settings.Save(ctx, llm.Update{Enabled: true, BaseURL: url, ModelID: "chat"})
	mustServe(t, err)
	embeddings, err := llm.NewFamilyEmbeddingStore(conn, familyID, key)
	mustServe(t, err)
	_, err = embeddings.Save(ctx, llm.EmbeddingUpdate{Enabled: true, BaseURL: url, ModelID: "embed"})
	mustServe(t, err)
	creds, err := audiobookshelf.NewFamilyCredentialStore(conn, familyID, key)
	mustServe(t, err)
	_, err = creds.Save(ctx, userID, url, "example-abs-token", []string{url})
	mustServe(t, err)
	work, err := lib.CreateWork(ctx, userID, library.CreateWorkInput{Title: "An unfinished journey", Owned: true})
	mustServe(t, err)
	reflection := "The journey felt slow at first."
	_, err = lib.UpsertUserState(ctx, userID, work.ID, library.UserStateInput{Reflection: &reflection})
	mustServe(t, err)
	return work.ID
}

func awaitStartupPass(t *testing.T, app *tenantServe, familyID, userID, workID, url string) {
	t.Helper()
	lease, err := app.pool.Acquire(familyID)
	mustServe(t, err)
	defer func() { mustServe(t, lease.Release()) }()
	lib := library.NewStore(lease.DB, lease.CoversDir)
	ctx := t.Context()
	for deadline := time.Now().Add(5 * time.Second); ; {
		rail, err := lib.GetDiscoverRail(ctx, userID)
		mustServe(t, err)
		if rail.Status == library.DiscoverStatusInsufficientHistory {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("startup did not refresh Discover: %+v", rail)
		}
		time.Sleep(10 * time.Millisecond)
	}
	work, err := lib.GetWork(ctx, userID, workID)
	mustServe(t, err)
	if work.EnrichmentError == "" {
		t.Error("enrichment did not record the upstream failure")
	}
	if job := work.UserBook.ImpressionExtraction; job == nil || job.Status != library.ExtractionFailed {
		t.Errorf("extractor did not process reflection: %+v", job)
	}
	vectors, err := lib.WorkEmbeddings(ctx, llm.EmbeddingSpaceID(url, "embed"), []string{workID})
	mustServe(t, err)
	if len(vectors) != 1 {
		t.Errorf("embedding pass saved %d vectors, want 1", len(vectors))
	}
	var synced string
	mustServe(t, lease.DB.QueryRowContext(ctx, "SELECT last_sync_at FROM audiobookshelf_connections WHERE user_id = ?", userID).Scan(&synced))
	if synced == "" {
		t.Error("Audiobookshelf pass did not record a successful sync")
	}
}

func awaitServeEvent(t *testing.T, event <-chan struct{}, message string) {
	t.Helper()
	select {
	case <-event:
	case <-time.After(5 * time.Second):
		t.Fatal(message)
	}
}

func TestServeFamilyProviderGuard(t *testing.T) {
	t.Parallel()
	dir, ctx := t.TempDir(), t.Context()
	control, err := db.OpenControl(filepath.Join(dir, "control.db"))
	mustServe(t, err)
	t.Cleanup(func() { mustServe(t, control.Close()) })
	pool, err := tenant.NewPool(dir, 2)
	mustServe(t, err)
	warnings, err := serveWarnings(ctx, control, dir, openwarnings.Config{Disabled: true})
	mustServe(t, err)
	families := &serveFamilies{control: control, key: serveTestKey(t), warnings: warnings, wake: func(string) {}}

	bootstrap, err := control.PublishBootstrap(ctx, db.NewID(), "House", "owner@example.test", "owner")
	mustServe(t, err)
	orphan, err := publishTestFamily(ctx, control, "Orphan")
	mustServe(t, err)
	for _, id := range []string{bootstrap.ID, orphan.ID} {
		lease, err := pool.Acquire(id)
		mustServe(t, err)
		for _, table := range []string{"household_llm_settings", "household_embedding_settings", "household_reranker_settings"} {
			_, err = lease.DB.ExecContext(ctx, `INSERT INTO `+table+` (id, enabled, base_url, model_id, updated_at) VALUES (1, 1, 'https://p.example', 'm', 1)`)
			mustServe(t, err)
		}
		_, err = families.forLease(ctx, id, lease)
		mustServe(t, err)
		want := 1
		if id == orphan.ID {
			want = 0
		}
		for _, table := range []string{"household_llm_settings", "household_embedding_settings", "household_reranker_settings"} {
			var enabled int
			mustServe(t, lease.DB.QueryRowContext(ctx, `SELECT enabled FROM `+table).Scan(&enabled))
			if enabled != want {
				t.Fatalf("family %s %s enabled=%d want %d", id, table, enabled, want)
			}
		}
		mustServe(t, lease.Release())
	}
}

func TestServeAllowInstanceAdminRolesConfig(t *testing.T) {
	t.Run("unset defaults false", func(t *testing.T) {
		t.Setenv("ONSHELF_ALLOW_INSTANCE_ADMIN_ROLES", "")
		cfg, err := tenantServeConfig()
		mustServe(t, err)
		if cfg.router.AllowInstanceAdminRoles {
			t.Fatal("default AllowInstanceAdminRoles = true, want false")
		}
	})
	for _, tc := range []struct {
		raw  string
		want bool
	}{
		{"0", false},
		{"1", true},
		{" 1 ", true},
	} {
		t.Run("value="+tc.raw, func(t *testing.T) {
			t.Setenv("ONSHELF_ALLOW_INSTANCE_ADMIN_ROLES", tc.raw)
			cfg, err := tenantServeConfig()
			mustServe(t, err)
			if cfg.router.AllowInstanceAdminRoles != tc.want {
				t.Fatalf("AllowInstanceAdminRoles = %v, want %v", cfg.router.AllowInstanceAdminRoles, tc.want)
			}
		})
	}
	for _, raw := range []string{"true", "yes", "2", "-1"} {
		t.Run("invalid="+raw, func(t *testing.T) {
			t.Setenv("ONSHELF_ALLOW_INSTANCE_ADMIN_ROLES", raw)
			_, err := tenantServeConfig()
			if err == nil || !strings.Contains(err.Error(), "ONSHELF_ALLOW_INSTANCE_ADMIN_ROLES") {
				t.Fatalf("tenantServeConfig() err = %v, want one naming ONSHELF_ALLOW_INSTANCE_ADMIN_ROLES", err)
			}
		})
	}
}

func TestServeAllowInstanceAdminRolesWiring(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want bool
	}{
		{"disabled", "0", false},
		{"enabled", "1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ONSHELF_ALLOW_INSTANCE_ADMIN_ROLES", tc.raw)
			cfg, err := tenantServeConfig()
			mustServe(t, err)
			cfg.metadata.Disabled = true
			cfg.openWarnings = openwarnings.Config{Disabled: true}
			app := startTenantTest(t, t.TempDir(), serveTestKey(t), cfg)

			checkUser := func(label string, body []byte) {
				t.Helper()
				var payload struct {
					User struct {
						AllowInstanceAdminRoles bool `json:"allow_instance_admin_roles"`
					} `json:"user"`
				}
				mustServe(t, json.Unmarshal(body, &payload))
				if payload.User.AllowInstanceAdminRoles != tc.want {
					t.Fatalf("%s allow_instance_admin_roles = %v, want %v (%s)", label, payload.User.AllowInstanceAdminRoles, tc.want, body)
				}
			}

			setup := tenantRequest(t, app, http.StatusCreated, "POST", "/auth/setup", tenantSetup, nil)
			checkUser("setup", setup.Body.Bytes())
			var cookie *http.Cookie
			for _, c := range setup.Result().Cookies() {
				if c.Name == auth.SessionCookieName {
					cookie = c
				}
			}
			if cookie == nil {
				t.Fatal("setup did not issue a session cookie")
			}
			status := tenantRequest(t, app, http.StatusOK, "GET", "/auth/status", "", cookie)
			checkUser("status", status.Body.Bytes())
			login := tenantRequest(t, app, http.StatusOK, "POST", "/auth/login", `{"email":"admin@example.test","password":"password123"}`, nil)
			checkUser("login", login.Body.Bytes())
			for _, c := range login.Result().Cookies() {
				if c.Name == auth.SessionCookieName {
					cookie = c
				}
			}
			me := tenantRequest(t, app, http.StatusOK, "GET", "/auth/me", "", cookie)
			var mePayload struct {
				AllowInstanceAdminRoles bool `json:"allow_instance_admin_roles"`
			}
			mustServe(t, json.Unmarshal(me.Body.Bytes(), &mePayload))
			if mePayload.AllowInstanceAdminRoles != tc.want {
				t.Fatalf("me allow_instance_admin_roles = %v, want %v (%s)", mePayload.AllowInstanceAdminRoles, tc.want, me.Body)
			}
		})
	}
}

func TestPoolCapacityFromEnv(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]int{"": 8, "  ": 8, "1": 1, " 3 ": 3} {
		got, err := poolCapacityFromEnv(func(string) string { return raw })
		if err != nil || got != want {
			t.Fatalf("%q = %d, %v; want %d", raw, got, err, want)
		}
	}
	for _, raw := range []string{"0", "-1", "abc", "1.5", "99999999999999999999"} {
		_, err := poolCapacityFromEnv(func(string) string { return raw })
		if err == nil || !strings.Contains(err.Error(), "ONSHELF_TENANT_POOL_CAPACITY") {
			t.Fatalf("%q: want error naming var, got %v", raw, err)
		}
	}
}

func TestServeFamiliesCacheEviction(t *testing.T) {
	t.Parallel()
	dir, ctx := t.TempDir(), t.Context()
	control, err := db.OpenControl(filepath.Join(dir, "control.db"))
	mustServe(t, err)
	t.Cleanup(func() { mustServe(t, control.Close()) })
	pool, err := tenant.NewPool(dir, 1)
	mustServe(t, err)
	t.Cleanup(func() { mustServe(t, pool.Close()) })
	warnings, err := serveWarnings(ctx, control, dir, openwarnings.Config{Disabled: true})
	mustServe(t, err)
	families := &serveFamilies{control: control, key: serveTestKey(t), warnings: warnings, wake: func(string) {}}
	pool.SetOnEvict(families.evict)
	a, err := publishTestFamily(ctx, control, "A")
	mustServe(t, err)
	b, err := publishTestFamily(ctx, control, "B")
	mustServe(t, err)

	acquire := func(id string) (*tenant.Lease, func()) {
		lease, err := pool.Acquire(id)
		mustServe(t, err)
		var once sync.Once
		release := func() { once.Do(func() { mustServe(t, lease.Release()) }) }
		t.Cleanup(release)
		return lease, release
	}
	lease, releaseA := acquire(a.ID)
	first, err := families.forLease(t.Context(), a.ID, lease)
	mustServe(t, err)
	again, err := families.forLease(t.Context(), a.ID, lease)
	mustServe(t, err)
	if first != again {
		t.Fatal("expected cached family reuse")
	}
	oldConn := lease.DB
	releaseA()

	lb, releaseB := acquire(b.ID) // evicts A
	if _, ok := families.entries[a.ID]; ok {
		t.Fatal("evicted family still cached")
	}
	_, err = families.forLease(t.Context(), b.ID, lb)
	mustServe(t, err)
	releaseB()

	la, _ := acquire(a.ID) // reopen A; evicts B
	fresh, err := families.forLease(t.Context(), a.ID, la)
	mustServe(t, err)
	families.evict(a.ID, oldConn) // delayed callback for the stale handle
	if e := families.entries[a.ID]; e.family != fresh || e.conn != la.DB {
		t.Fatal("delayed evict removed newer handle")
	}
	if len(families.entries) > 1 {
		t.Fatalf("stale entries retained after eviction: %d", len(families.entries))
	}
}

func TestServeTenantHardcoverBackfill(t *testing.T) {
	t.Parallel()
	dir, key := t.TempDir(), serveTestKey(t)
	first := startTenantTest(t, dir, key, serveConfig{poolCapacity: defaultTenantPoolCapacity, openWarnings: openwarnings.Config{Disabled: true}})
	user, cookie := tenantAdmin(t, first)
	familyID, _ := auth.SessionFamilyID(cookie.Value)
	mustServe(t, first.Close())

	conn, err := db.Open(filepath.Join(dir, "families", familyID, "onshelf.db"))
	mustServe(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	lib := library.NewStore(conn, "")
	ctx := t.Context()
	work, err := lib.CreateWork(ctx, user.ID, library.CreateWorkInput{Title: "Dune", Authors: []string{"Frank Herbert"}, EnrichmentStatus: "complete"})
	mustServe(t, err)

	sentinel := make(chan struct{}, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/search.json":
			if strings.Contains(r.URL.Query().Get("q"), "Sentinel") {
				select {
				case sentinel <- struct{}{}:
				default:
				}
			}
			_, _ = io.WriteString(w, `{"docs":[{"title":"Dune","author_name":["Frank Herbert"]}]}`)
		case r.URL.Path == "/hardcover":
			var req struct{ Query string }
			_ = json.NewDecoder(r.Body).Decode(&req)
			if strings.HasPrefix(req.Query, "query SeriesBibliography") {
				_, _ = io.WriteString(w, `{"data":{"series":[]}}`)
				return
			}
			_, _ = io.WriteString(w, `{"data":{"books":[{"id":42,"title":"Dune","book_series":[{"position":1,"series":{"name":"Dune"}}],"contributions":[{"author":{"name":"Frank Herbert"}}]}]}}`)
		default:
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(upstream.Close)
	app := startTenantTest(t, dir, key, serveConfig{
		poolCapacity: defaultTenantPoolCapacity,
		metadata: metadata.Config{
			OpenLibraryBase: upstream.URL, GoogleBooksBase: upstream.URL,
			HardcoverURL: upstream.URL + "/hardcover", HardcoverToken: "hc-token", HTTPClient: upstream.Client(),
		},
		openWarnings: openwarnings.Config{Disabled: true},
	})

	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		got, err := lib.GetWork(ctx, user.ID, work.ID)
		mustServe(t, err)
		if len(got.Series) == 1 && got.Series[0].Name == "Dune" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("tenant pass did not backfill series: %+v", got.Series)
		}
	}
	var checked int
	var gen int64
	query := `SELECT hardcover_series_checked, enrichment_generation FROM works WHERE id = ?`
	mustServe(t, conn.QueryRowContext(ctx, query, work.ID).Scan(&checked, &gen))
	if checked != 1 {
		t.Fatalf("hardcover_series_checked = %d, want 1", checked)
	}

	// A later pass (proved by the sentinel lookup) must not requeue the checked work.
	_, err = conn.ExecContext(ctx, `DELETE FROM work_series WHERE work_id = ?`, work.ID)
	mustServe(t, err)
	_, err = lib.CreateWork(ctx, user.ID, library.CreateWorkInput{Title: "Sentinel"})
	mustServe(t, err)
	app.coordinator.Wake(familyID)
	awaitServeEvent(t, sentinel, "second pass did not run")
	var genAfter int64
	mustServe(t, conn.QueryRowContext(ctx, query, work.ID).Scan(&checked, &genAfter))
	if genAfter != gen {
		t.Fatalf("checked work requeued: generation %d -> %d", gen, genAfter)
	}
}
