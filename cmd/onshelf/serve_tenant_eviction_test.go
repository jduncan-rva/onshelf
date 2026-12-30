package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/audiobookshelf"
	"github.com/jduncan-rva/onshelf/internal/importer"
	"github.com/jduncan-rva/onshelf/internal/tenant"
)

const evictionWait = 10 * time.Second

type tenantImportResult struct {
	status int
	body   string
	err    error
}

// acquireOwnLease leases fam's handle on the capacity-one pool, retrying only
// while a background coordinator pass holds the other family's handle.
func acquireOwnLease(t *testing.T, f *tenantFixture, fam tenantFamily) *tenant.Lease {
	t.Helper()
	deadline := time.Now().Add(evictionWait)
	for {
		lease, err := f.app.pool.Acquire(fam.ID)
		if err == nil {
			return lease
		}
		if !errors.Is(err, tenant.ErrFull) || time.Now().After(deadline) {
			t.Fatalf("acquire family %s lease: %v", fam.ID, err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// expectCapacityDenial asserts the documented retryable 503 and no data from
// either family.
func expectCapacityDenial(t *testing.T, label string, res *http.Response, body []byte, forbidden ...string) {
	t.Helper()
	if res.StatusCode != http.StatusServiceUnavailable || res.Header.Get("Retry-After") != "1" {
		t.Fatalf("%s: got %d (Retry-After %q) want retryable 503: %s", label, res.StatusCode, res.Header.Get("Retry-After"), body)
	}
	for _, s := range forbidden {
		if strings.Contains(string(body), s) {
			t.Fatalf("%s: capacity denial leaked %q: %s", label, s, body)
		}
	}
}

// familyWorks lists fam's works, tolerating only the documented capacity
// denial while a background pass briefly holds the other family's handle.
func familyWorks(t *testing.T, f *tenantFixture, fam tenantFamily, forbidden ...string) string {
	t.Helper()
	deadline := time.Now().Add(evictionWait)
	for {
		res, body := f.request(http.MethodGet, "/api/v1/works", nil, tenantCreds{cookie: fam.Admin.Cookie})
		if res.StatusCode == http.StatusOK {
			return string(body)
		}
		expectCapacityDenial(t, "works "+fam.ID, res, body, forbidden...)
		if time.Now().After(deadline) {
			t.Fatalf("family %s stayed at capacity for %s", fam.ID, evictionWait)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestServeTenantIntegrationEviction(t *testing.T) {
	t.Parallel()
	f := newTenantFixture(t, func(cfg *serveConfig) { cfg.poolCapacity = 1 })
	const firstTitle, secondTitle = "First Eviction Sentinel", "Second Eviction Sentinel"
	const importedTitle = "Imported During Overlap"
	f.seedWork(f.first, firstTitle)
	f.seedWork(f.second, secondTitle)

	// Expect: 100-continue holds the CSV body until the import handler first
	// reads it, which happens only after the router leased the first family.
	tr := f.server.Client().Transport.(*http.Transport).Clone()
	tr.ExpectContinueTimeout = time.Hour
	t.Cleanup(tr.CloseIdleConnections)
	client := &http.Client{Transport: tr}

	body, writer := io.Pipe()
	t.Cleanup(func() { _ = writer.CloseWithError(errors.New("test ended")) })
	req := f.newRequest(http.MethodPost, "/api/v1/import/storygraph", body, "text/csv", tenantCreds{bearer: f.first.Admin.APIKey})
	req.Header.Set("Expect", "100-continue")

	// Pin the first family's handle so a background pass on the second family
	// cannot make the import itself hit capacity.
	pin := acquireOwnLease(t, f, f.first)
	results := make(chan tenantImportResult, 1)
	go func() {
		res, err := client.Do(req)
		if err != nil {
			results <- tenantImportResult{err: err}
			return
		}
		defer func() { _ = res.Body.Close() }()
		raw, err := io.ReadAll(res.Body)
		results <- tenantImportResult{status: res.StatusCode, body: string(raw), err: err}
	}()

	wrote := make(chan error, 1)
	go func() {
		_, err := io.WriteString(writer, "Title,Authors,Read Status,Owned?\n")
		wrote <- err
	}()
	select {
	case err := <-wrote:
		mustServe(t, err)
	case r := <-results:
		t.Fatalf("import finished before reading its body: %+v", r)
	case <-time.After(evictionWait):
		t.Fatal("import handler never read its body")
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	mustServe(t, pin.Release()) // the in-flight import now holds the only lease

	t.Run("overlap", func(t *testing.T) {
		if err := f.app.pool.Evict(f.first.ID); !errors.Is(err, tenant.ErrOutstanding) {
			t.Fatalf("evict in-flight family: got %v want ErrOutstanding", err)
		}
		same := f.expect(http.StatusOK, http.MethodGet, "/api/v1/works", nil, tenantCreds{cookie: f.first.Admin.Cookie})
		if !strings.Contains(string(same), firstTitle) || strings.Contains(string(same), secondTitle) {
			t.Fatalf("same-family works during import: %s", same)
		}
		for label, creds := range map[string]tenantCreds{
			"cookie": {cookie: f.second.Admin.Cookie},
			"bearer": {bearer: f.second.Admin.APIKey},
		} {
			res, raw := f.request(http.MethodGet, "/api/v1/works", nil, creds)
			expectCapacityDenial(t, "other-family "+label, res, raw, firstTitle, secondTitle)
		}
		res, raw := f.mcpCall(tenantCreds{bearer: f.second.Admin.APIKey}, "tools/call", map[string]any{
			"name": "search_library", "arguments": map[string]any{},
		})
		expectCapacityDenial(t, "other-family mcp", res, raw, firstTitle, secondTitle)
	})

	_, err := io.WriteString(writer, importedTitle+",Overlap Author,to-read,Yes\n")
	mustServe(t, err)
	mustServe(t, writer.Close())
	var imported tenantImportResult
	select {
	case imported = <-results:
	case <-time.After(evictionWait):
		t.Fatal("import did not finish after its body closed")
	}
	mustServe(t, imported.err)
	if imported.status != http.StatusOK {
		t.Fatalf("import: got %d: %s", imported.status, imported.body)
	}
	var sum importer.Summary
	mustServe(t, json.Unmarshal([]byte(imported.body), &sum))
	if sum.WorksCreated != 1 || sum.CopiesAdded != 1 || len(sum.Errors) != 0 {
		t.Fatalf("import summary: %s", imported.body)
	}

	// Capacity one: each switch evicts the other family's idle handle and
	// reopens this one from disk.
	for range 3 {
		second := familyWorks(t, f, f.second, firstTitle, importedTitle)
		if !strings.Contains(second, secondTitle) || strings.Contains(second, firstTitle) || strings.Contains(second, importedTitle) {
			t.Fatalf("second family works after eviction: %s", second)
		}
		first := familyWorks(t, f, f.first, secondTitle)
		if !strings.Contains(first, firstTitle) || !strings.Contains(first, importedTitle) || strings.Contains(first, secondTitle) {
			t.Fatalf("first family works after reopen: %s", first)
		}
	}
}

func TestServeTenantMultiFamilyConcurrentNo503(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}, 1), make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/me" {
			select {
			case entered <- struct{}{}:
			default:
			}
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			_, _ = io.WriteString(w, `{"id":"reader","mediaProgress":[]}`)
			return
		}
		_, _ = io.WriteString(w, `{"libraries":[]}`)
	}))
	// Registered after the fixture below so it runs first: unblock the pass,
	// then close the upstream, before the app closes.
	f := newTenantFixture(t, func(cfg *serveConfig) {
		cfg.abs = audiobookshelf.Config{AllowedURLsEnv: upstream.URL, HTTPClient: upstream.Client()}
	})
	t.Cleanup(upstream.Close)
	t.Cleanup(unblock)
	f.seedWork(f.first, "Concurrent One")
	f.seedWork(f.second, "Concurrent Two")

	lease, err := f.app.pool.Acquire(f.first.ID)
	mustServe(t, err)
	creds, err := audiobookshelf.NewFamilyCredentialStore(lease.DB, f.first.ID, f.key)
	if err == nil {
		_, err = creds.Save(t.Context(), f.first.Admin.ID, upstream.URL, "example-abs-token", []string{upstream.URL})
	}
	mustServe(t, lease.Release())
	mustServe(t, err)

	// A real background pass is now parked inside the first family's poll.
	f.app.coordinator.Wake(f.first.ID)
	awaitServeEvent(t, entered, "background pass did not start")

	var wg sync.WaitGroup
	errs := make(chan string, 64)
	for _, fam := range []tenantFamily{f.first, f.second} {
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 10 {
					req := f.newRequest(http.MethodGet, "/api/v1/works", nil, "", tenantCreds{cookie: fam.Admin.Cookie})
					res, err := f.server.Client().Do(req)
					if err != nil {
						errs <- err.Error()
						return
					}
					_, _ = io.Copy(io.Discard, res.Body)
					_ = res.Body.Close()
					if res.StatusCode != http.StatusOK {
						errs <- res.Status
						return
					}
				}
			}()
		}
	}
	wg.Wait()
	unblock()
	close(errs)
	for e := range errs {
		t.Errorf("request failed with pass active: %s", e)
	}

	// Both handles are live under the default capacity; switching families
	// reuses each cached serveFamily.
	la, err := f.app.pool.Acquire(f.first.ID)
	mustServe(t, err)
	t.Cleanup(func() { mustServe(t, la.Release()) })
	lb, err := f.app.pool.Acquire(f.second.ID)
	mustServe(t, err)
	t.Cleanup(func() { mustServe(t, lb.Release()) })
	families := &serveFamilies{control: f.app.control, key: f.key, maxWorks: f.cfg.familyMaxWorks, metadata: f.cfg.metadata, abs: f.cfg.abs, warnings: f.app.warnings}
	var wantA, wantB *serveFamily
	for range 3 {
		a, err := families.forLease(t.Context(), f.first.ID, la)
		mustServe(t, err)
		b, err := families.forLease(t.Context(), f.second.ID, lb)
		mustServe(t, err)
		if wantA == nil {
			wantA, wantB = a, b
		}
		if a != wantA || b != wantB || a == b {
			t.Fatal("family switch did not reuse cached serveFamily instances")
		}
	}
}
