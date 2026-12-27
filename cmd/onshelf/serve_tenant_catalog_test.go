package main

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/library"
)

type tenantCatalog struct {
	work, author, series, covers  string
	title, authorName, seriesName string
	cover, photo                  []byte
}

func seedTenantCatalog(t *testing.T, f *tenantFixture, fam tenantFamily, marker string) tenantCatalog {
	t.Helper()
	lease, err := f.app.pool.Acquire(fam.ID)
	mustServe(t, err)
	defer func() { mustServe(t, lease.Release()) }()
	c := tenantCatalog{covers: lease.CoversDir, title: marker + " Work", authorName: marker + " Author", seriesName: marker + " Series", cover: []byte(marker + " cover bytes"), photo: []byte(marker + " photo bytes")}
	pos := 1.0
	work, err := library.NewStore(lease.DB, lease.CoversDir).CreateWork(t.Context(), fam.Admin.ID, library.CreateWorkInput{Title: c.title, Authors: []string{c.authorName}, SeriesName: c.seriesName, SeriesPosition: &pos, Status: "read"})
	mustServe(t, err)
	c.work, c.author = work.ID, work.Authors[0].ID
	mustServe(t, lease.DB.QueryRowContext(t.Context(), `SELECT series_id FROM work_series WHERE work_id = ?`, c.work).Scan(&c.series))
	mustServe(t, os.MkdirAll(c.covers, 0755))
	mustServe(t, os.WriteFile(filepath.Join(c.covers, "cover.png"), c.cover, 0644))
	mustServe(t, os.WriteFile(filepath.Join(c.covers, "photo.jpg"), c.photo, 0644))
	_, err = lease.DB.ExecContext(t.Context(), `UPDATE works SET cover_path = 'cover.png' WHERE id = ?`, c.work)
	mustServe(t, err)
	_, err = lease.DB.ExecContext(t.Context(), `UPDATE authors SET photo_path = 'photo.jpg' WHERE id = ?`, c.author)
	mustServe(t, err)
	return c
}

func TestServeTenantIntegrationCatalog(t *testing.T) {
	t.Parallel()
	f := newTenantFixture(t)
	a := seedTenantCatalog(t, f, f.first, "First Sentinel")
	b := seedTenantCatalog(t, f, f.second, "Second Sentinel")
	for _, pair := range []struct {
		fam          tenantFamily
		own, foreign tenantCatalog
	}{{f.first, a, b}, {f.second, b, a}} {
		creds := tenantCreds{cookie: pair.fam.Admin.Cookie}
		for _, tc := range []struct{ path, marker string }{{"/api/v1/works/" + pair.own.work, pair.own.title}, {"/api/v1/authors/" + pair.own.author, pair.own.authorName}, {"/api/v1/series/" + pair.own.series, pair.own.seriesName}} {
			body := f.expect(http.StatusOK, http.MethodGet, tc.path, nil, creds)
			if !strings.Contains(string(body), tc.marker) {
				t.Fatalf("%s missing %q: %s", tc.path, tc.marker, body)
			}
		}
		for _, tc := range []struct {
			path string
			want []byte
		}{{"/api/v1/covers/" + pair.own.work, pair.own.cover}, {"/api/v1/authors/" + pair.own.author + "/photo", pair.own.photo}} {
			body := f.expect(http.StatusOK, http.MethodGet, tc.path, nil, creds)
			if !bytes.Equal(body, tc.want) {
				t.Fatalf("%s got %q want %q", tc.path, body, tc.want)
			}
		}
		for _, path := range []string{"/api/v1/works/" + pair.foreign.work, "/api/v1/authors/" + pair.foreign.author, "/api/v1/series/" + pair.foreign.series, "/api/v1/covers/" + pair.foreign.work, "/api/v1/authors/" + pair.foreign.author + "/photo"} {
			assertCatalogDenied(t, f, http.MethodGet, path, nil, creds, pair.foreign)
		}
	}
	assertCatalogDenied(t, f, http.MethodPatch, "/api/v1/works/"+b.work, map[string]string{"title": "Tampered"}, tenantCreds{cookie: f.first.Admin.Cookie}, b)
	body := f.expect(http.StatusOK, http.MethodGet, "/api/v1/works/"+b.work, nil, tenantCreds{cookie: f.second.Admin.Cookie})
	if !strings.Contains(string(body), b.title) || strings.Contains(string(body), "Tampered") {
		t.Fatalf("foreign work changed: %s", body)
	}

	// A stored basename resolving through a symlink must not escape to the other family.
	for _, tc := range []struct{ column, table, id, route, target string }{
		{"cover_path", "works", a.work, "/api/v1/covers/" + a.work, filepath.Join(b.covers, "cover.png")},
		{"photo_path", "authors", a.author, "/api/v1/authors/" + a.author + "/photo", filepath.Join(b.covers, "photo.jpg")},
	} {
		link := filepath.Join(a.covers, tc.column+"-escape")
		mustServe(t, os.Symlink(tc.target, link))
		lease, err := f.app.pool.Acquire(f.first.ID)
		mustServe(t, err)
		_, err = lease.DB.ExecContext(t.Context(), "UPDATE "+tc.table+" SET "+tc.column+" = ? WHERE id = ?", link, tc.id)
		mustServe(t, err)
		mustServe(t, lease.Release())
		assertCatalogDenied(t, f, http.MethodGet, tc.route, nil, tenantCreds{cookie: f.first.Admin.Cookie}, b, link, tc.target)
	}
}

func assertCatalogDenied(t *testing.T, f *tenantFixture, method, path string, payload any, creds tenantCreds, foreign tenantCatalog, extra ...string) {
	t.Helper()
	res, body := f.request(method, path, payload, creds)
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("%s %s: got %d, want 404: %s", method, path, res.StatusCode, body)
	}
	forbidden := append([]string{foreign.title, foreign.authorName, foreign.seriesName, string(foreign.cover), string(foreign.photo), foreign.covers}, extra...)
	for _, s := range forbidden {
		if strings.Contains(string(body), s) {
			t.Fatalf("%s leaked %q: %s", path, s, body)
		}
	}
}
