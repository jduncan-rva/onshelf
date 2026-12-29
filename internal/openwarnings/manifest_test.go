package openwarnings

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func validManifest(t *testing.T) Manifest {
	t.Helper()
	return newRelease(t, "1.0.0").manifest
}

func marshalManifest(t *testing.T, m Manifest) []byte {
	t.Helper()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func removeArtifact(m *Manifest, name string) {
	kept := m.Artifacts[:0]
	for _, a := range m.Artifacts {
		if a.Name != name {
			kept = append(kept, a)
		}
	}
	m.Artifacts = kept
}

func mutateArtifact(m *Manifest, name string, fn func(*Artifact)) {
	for i := range m.Artifacts {
		if m.Artifacts[i].Name == name {
			fn(&m.Artifacts[i])
			return
		}
	}
}

func TestOpenWarningsManifestRejectsInvalidInput(t *testing.T) {
	t.Parallel()
	base := validManifest(t)
	validHash := strings.Repeat("a", 64)
	overLen := strings.Repeat("v", maxVersionLength+1)
	overURL := "https://example.org/" + strings.Repeat("a", maxContributeURL)

	cases := []struct {
		name    string
		build   func() []byte
		wantErr string
	}{
		{
			name:    "malformed json",
			build:   func() []byte { return []byte(`{"version":"1.0.0"`) },
			wantErr: "decode manifest",
		},
		{
			name: "blank version",
			build: func() []byte {
				m := base
				m.Version = ""
				return marshalManifest(t, m)
			},
			wantErr: "manifest version",
		},
		{
			name: "whitespace version",
			build: func() []byte {
				m := base
				m.Version = "   "
				return marshalManifest(t, m)
			},
			wantErr: "manifest version",
		},
		{
			name: "over-length version",
			build: func() []byte {
				m := base
				m.Version = overLen
				return marshalManifest(t, m)
			},
			wantErr: "manifest version",
		},
		{
			name: "blank schema_version",
			build: func() []byte {
				m := base
				m.SchemaVersion = "  "
				return marshalManifest(t, m)
			},
			wantErr: "manifest schema_version is missing or too long",
		},
		{
			name: "over-length schema_version",
			build: func() []byte {
				m := base
				m.SchemaVersion = overLen
				return marshalManifest(t, m)
			},
			wantErr: "manifest schema_version is missing or too long",
		},
		{
			name: "blank taxonomy_version",
			build: func() []byte {
				m := base
				m.TaxonomyVersion = ""
				return marshalManifest(t, m)
			},
			wantErr: "manifest taxonomy_version is missing or too long",
		},
		{
			name: "over-length taxonomy_version",
			build: func() []byte {
				m := base
				m.TaxonomyVersion = overLen
				return marshalManifest(t, m)
			},
			wantErr: "manifest taxonomy_version is missing or too long",
		},
		{
			name: "blank generated_at",
			build: func() []byte {
				m := base
				m.GeneratedAt = "\t"
				return marshalManifest(t, m)
			},
			wantErr: "manifest generated_at is missing or too long",
		},
		{
			name: "over-length generated_at",
			build: func() []byte {
				m := base
				m.GeneratedAt = overLen
				return marshalManifest(t, m)
			},
			wantErr: "manifest generated_at is missing or too long",
		},
		{
			name: "duplicate tracked artifact name",
			build: func() []byte {
				m := base
				m.Artifacts = append(append([]Artifact{}, m.Artifacts...), Artifact{Name: artifactNotice, SHA256: validHash, SizeBytes: 10})
				return marshalManifest(t, m)
			},
			wantErr: "manifest lists artifact " + artifactNotice + " twice",
		},
		{
			name: "duplicate untracked artifact name",
			build: func() []byte {
				m := base
				m.Artifacts = append(append([]Artifact{}, m.Artifacts...),
					Artifact{Name: "notes.txt", SHA256: "", SizeBytes: 1},
					Artifact{Name: "notes.txt", SHA256: "", SizeBytes: 2},
				)
				return marshalManifest(t, m)
			},
			wantErr: "manifest lists artifact notes.txt twice",
		},
		{
			name: "missing sqlite.gz artifact",
			build: func() []byte {
				m := base
				m.Artifacts = append([]Artifact{}, m.Artifacts...)
				removeArtifact(&m, artifactSQLiteGz)
				return marshalManifest(t, m)
			},
			wantErr: "manifest is missing artifact " + artifactSQLiteGz,
		},
		{
			name: "missing taxonomy artifact",
			build: func() []byte {
				m := base
				m.Artifacts = append([]Artifact{}, m.Artifacts...)
				removeArtifact(&m, artifactTaxonomy)
				return marshalManifest(t, m)
			},
			wantErr: "manifest is missing artifact " + artifactTaxonomy,
		},
		{
			name: "missing notice artifact",
			build: func() []byte {
				m := base
				m.Artifacts = append([]Artifact{}, m.Artifacts...)
				removeArtifact(&m, artifactNotice)
				return marshalManifest(t, m)
			},
			wantErr: "manifest is missing artifact " + artifactNotice,
		},
		{
			name: "uppercase sha256",
			build: func() []byte {
				m := base
				m.Artifacts = append([]Artifact{}, m.Artifacts...)
				mutateArtifact(&m, artifactSQLiteGz, func(a *Artifact) { a.SHA256 = strings.Repeat("A", 64) })
				return marshalManifest(t, m)
			},
			wantErr: "manifest artifact " + artifactSQLiteGz + " has an invalid sha256",
		},
		{
			name: "short sha256",
			build: func() []byte {
				m := base
				m.Artifacts = append([]Artifact{}, m.Artifacts...)
				mutateArtifact(&m, artifactTaxonomy, func(a *Artifact) { a.SHA256 = strings.Repeat("a", 63) })
				return marshalManifest(t, m)
			},
			wantErr: "manifest artifact " + artifactTaxonomy + " has an invalid sha256",
		},
		{
			name: "long sha256",
			build: func() []byte {
				m := base
				m.Artifacts = append([]Artifact{}, m.Artifacts...)
				mutateArtifact(&m, artifactNotice, func(a *Artifact) { a.SHA256 = strings.Repeat("a", 65) })
				return marshalManifest(t, m)
			},
			wantErr: "manifest artifact " + artifactNotice + " has an invalid sha256",
		},
		{
			name: "non-hex sha256",
			build: func() []byte {
				m := base
				m.Artifacts = append([]Artifact{}, m.Artifacts...)
				mutateArtifact(&m, artifactSQLite, func(a *Artifact) { a.SHA256 = strings.Repeat("g", 64) })
				return marshalManifest(t, m)
			},
			wantErr: "manifest artifact " + artifactSQLite + " has an invalid sha256",
		},
		{
			name: "empty sha256",
			build: func() []byte {
				m := base
				m.Artifacts = append([]Artifact{}, m.Artifacts...)
				mutateArtifact(&m, artifactNotice, func(a *Artifact) { a.SHA256 = "" })
				return marshalManifest(t, m)
			},
			wantErr: "manifest artifact " + artifactNotice + " has an invalid sha256",
		},
		{
			name: "zero tracked size",
			build: func() []byte {
				m := base
				m.Artifacts = append([]Artifact{}, m.Artifacts...)
				mutateArtifact(&m, artifactSQLiteGz, func(a *Artifact) { a.SizeBytes = 0 })
				return marshalManifest(t, m)
			},
			wantErr: "manifest artifact " + artifactSQLiteGz + " size 0 outside 1..",
		},
		{
			name: "negative tracked size",
			build: func() []byte {
				m := base
				m.Artifacts = append([]Artifact{}, m.Artifacts...)
				mutateArtifact(&m, artifactSQLite, func(a *Artifact) { a.SizeBytes = -42 })
				return marshalManifest(t, m)
			},
			wantErr: "manifest artifact " + artifactSQLite + " size -42 outside 1..",
		},
		{
			name: "over-length contribute_url",
			build: func() []byte {
				m := base
				m.ContributeURL = overURL
				return marshalManifest(t, m)
			},
			wantErr: "manifest contribute_url is malformed",
		},
		{
			name: "leading whitespace contribute_url",
			build: func() []byte {
				m := base
				m.ContributeURL = " https://example.org/contribute"
				return marshalManifest(t, m)
			},
			wantErr: "manifest contribute_url is malformed",
		},
		{
			name: "trailing whitespace contribute_url",
			build: func() []byte {
				m := base
				m.ContributeURL = "https://example.org/contribute "
				return marshalManifest(t, m)
			},
			wantErr: "manifest contribute_url is malformed",
		},
		{
			name: "newline-padded contribute_url",
			build: func() []byte {
				m := base
				m.ContributeURL = "https://example.org/contribute\n"
				return marshalManifest(t, m)
			},
			wantErr: "manifest contribute_url is malformed",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := parseManifest(tc.build())
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantErr)
			}
		})
	}
}

func TestOpenWarningsManifestAllowsUntrackedArtifacts(t *testing.T) {
	t.Parallel()
	m := validManifest(t)
	m.Artifacts = append(m.Artifacts,
		Artifact{Name: "checksums.txt", SHA256: "NOT-A-SHA", SizeBytes: 0},
		Artifact{Name: "release.sig", SHA256: "", SizeBytes: -1},
	)
	parsed, err := parseManifest(marshalManifest(t, m))
	if err != nil {
		t.Fatalf("parseManifest rejected untracked artifacts: %v", err)
	}
	for _, want := range []string{"checksums.txt", "release.sig"} {
		if _, ok := parsed.artifact(want); !ok {
			t.Fatalf("untracked artifact %s not indexed", want)
		}
	}
}

func TestOpenWarningsManifestSyncRejectsBeforeArtifactDownload(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	initial := newRelease(t, "1.0.0")

	var (
		mu          sync.Mutex
		rawManifest []byte
		hits        = map[string]int{}
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		mu.Lock()
		hits[name]++
		override := rawManifest
		mu.Unlock()
		if name == artifactManifest {
			if override != nil {
				_, _ = w.Write(override)
				return
			}
			_ = json.NewEncoder(w).Encode(initial.manifest)
			return
		}
		body, ok := initial.files[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)

	s := f.service(t, Config{BaseURL: srv.URL + "/"})
	if err := s.SyncNow(context.Background()); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	beforeArtifacts := hits[artifactSQLiteGz] + hits[artifactTaxonomy] + hits[artifactNotice] + hits[artifactSQLite]
	beforeManifests := hits[artifactManifest]
	mu.Unlock()

	missingTax := newRelease(t, "2.0.0").manifest
	removeArtifact(&missingTax, artifactTaxonomy)

	badManifests := map[string][]byte{
		"malformed json":   []byte(`{"version":"2.0.0"`),
		"missing taxonomy": marshalManifest(t, missingTax),
	}
	for name, body := range badManifests {
		mu.Lock()
		rawManifest = body
		mu.Unlock()

		err := s.SyncNow(context.Background())
		if !errors.Is(err, ErrSyncFailed) {
			t.Fatalf("%s: err = %v, want ErrSyncFailed", name, err)
		}
		st := status(t, s)
		if !st.Installed || st.Version != "1.0.0" || st.LastError == "" || activeMetaVersion(t, s) != "1.0.0" || s.Taxonomy().Version != "tax-1.0.0" {
			t.Fatalf("%s: active release not preserved: %+v", name, st)
		}
		if dirs := releaseDirs(t, f); len(dirs) != 1 || !strings.HasPrefix(dirs[0], "1.0.0-") {
			t.Fatalf("%s: release dirs = %v", name, dirs)
		}
	}

	mu.Lock()
	afterArtifacts := hits[artifactSQLiteGz] + hits[artifactTaxonomy] + hits[artifactNotice] + hits[artifactSQLite]
	afterManifests := hits[artifactManifest]
	mu.Unlock()
	if afterArtifacts != beforeArtifacts {
		t.Fatalf("artifact requests made after malformed manifest: before=%d after=%d hits=%v", beforeArtifacts, afterArtifacts, hits)
	}
	if afterManifests != beforeManifests+len(badManifests) {
		t.Fatalf("manifest requests = %d, want %d", afterManifests, beforeManifests+len(badManifests))
	}
}
