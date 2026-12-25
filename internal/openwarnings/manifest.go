package openwarnings

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/library"
)

// Release artifact names published next to manifest.json.
const (
	artifactManifest  = "manifest.json"
	artifactSQLiteGz  = "openwarnings.sqlite.gz"
	artifactSQLite    = "openwarnings.sqlite"
	artifactTaxonomy  = "taxonomy.json"
	artifactNotice    = "NOTICE.md"
	maxManifestBytes  = 1 << 20
	maxSQLiteGzBytes  = 256 << 20
	maxSQLiteBytes    = 1 << 30
	maxTaxonomyBytes  = 8 << 20
	maxNoticeBytes    = 256 << 10
	maxVersionLength  = 64
	maxContributeURL  = 2048
	releaseHashPrefix = 12
)

// artifactCaps bounds the declared size of every artifact OnShelf downloads or decompresses.
var artifactCaps = map[string]int64{
	artifactSQLiteGz: maxSQLiteGzBytes,
	artifactSQLite:   maxSQLiteBytes,
	artifactTaxonomy: maxTaxonomyBytes,
	artifactNotice:   maxNoticeBytes,
}

var (
	versionPattern = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._+-]*$`)
	sha256Pattern  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Counts summarizes an OpenWarnings release as published in manifest.json.
type Counts struct {
	Domains          int64 `json:"domains"`
	TaxonomyWarnings int64 `json:"taxonomy_warnings"`
	Works            int64 `json:"works"`
	Warnings         int64 `json:"warnings"`
	Assertions       int64 `json:"assertions"`
	VerifiedNone     int64 `json:"verified_none"`
}

// Artifact is one published release file with its exact size and SHA-256.
type Artifact struct {
	Name      string `json:"name"`
	SHA256    string `json:"sha256"`
	SizeBytes int64  `json:"size_bytes"`
}

// Manifest is a validated OpenWarnings release manifest.json.
type Manifest struct {
	Version         string     `json:"version"`
	SchemaVersion   string     `json:"schema_version"`
	TaxonomyVersion string     `json:"taxonomy_version"`
	GeneratedAt     string     `json:"generated_at"`
	ContributeURL   string     `json:"contribute_url,omitempty"`
	Counts          Counts     `json:"counts"`
	Artifacts       []Artifact `json:"artifacts"`

	byName map[string]Artifact
}

// parseManifest decodes and validates manifest.json; any invalid field rejects the whole release.
func parseManifest(data []byte) (*Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("decode manifest: %w", err)
	}
	if err := validateVersion("version", m.Version); err != nil {
		return nil, err
	}
	for field, value := range map[string]string{"schema_version": m.SchemaVersion, "taxonomy_version": m.TaxonomyVersion, "generated_at": m.GeneratedAt} {
		if strings.TrimSpace(value) == "" || len(value) > maxVersionLength {
			return nil, fmt.Errorf("manifest %s is missing or too long", field)
		}
	}
	if err := validateContributeURL(m.ContributeURL); err != nil {
		return nil, err
	}
	if err := m.indexArtifacts(); err != nil {
		return nil, err
	}
	for _, name := range []string{artifactSQLiteGz, artifactTaxonomy, artifactNotice} {
		if _, ok := m.byName[name]; !ok {
			return nil, fmt.Errorf("manifest is missing artifact %s", name)
		}
	}
	return &m, nil
}

func (m *Manifest) indexArtifacts() error {
	m.byName = make(map[string]Artifact, len(m.Artifacts))
	for _, a := range m.Artifacts {
		if _, dup := m.byName[a.Name]; dup {
			return fmt.Errorf("manifest lists artifact %s twice", a.Name)
		}
		m.byName[a.Name] = a
		limit, tracked := artifactCaps[a.Name]
		if !tracked {
			continue
		}
		if !sha256Pattern.MatchString(a.SHA256) {
			return fmt.Errorf("manifest artifact %s has an invalid sha256", a.Name)
		}
		if a.SizeBytes <= 0 || a.SizeBytes > limit {
			return fmt.Errorf("manifest artifact %s size %d outside 1..%d bytes", a.Name, a.SizeBytes, limit)
		}
	}
	return nil
}

func (m *Manifest) artifact(name string) (Artifact, bool) {
	a, ok := m.byName[name]
	return a, ok
}

func validateVersion(field, v string) error {
	if len(v) > maxVersionLength || !versionPattern.MatchString(v) {
		return fmt.Errorf("manifest %s %q is invalid", field, v)
	}
	return nil
}

// parseManifestContributeURL validates a manifest contribute_url and returns (nil, nil) when
// empty. Non-empty values must be absolute HTTPS URLs to a public host without credentials,
// query string (including a bare '?'), or fragment.
func parseManifestContributeURL(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, nil
	}
	if len(raw) > maxContributeURL || strings.TrimSpace(raw) != raw {
		return nil, errors.New("manifest contribute_url is malformed")
	}
	u, err := library.CheckCoverURL(raw, library.PublicCoverAddr)
	if err != nil {
		return nil, fmt.Errorf("manifest contribute_url rejected: %w", err)
	}
	if u.Scheme != "https" || u.Opaque != "" {
		return nil, errors.New("manifest contribute_url must be an absolute https URL")
	}
	if hasQueryOrFragment(u, raw) {
		return nil, fmt.Errorf("manifest contribute_url %s must not include query or fragment", redactURL(u))
	}
	return u, nil
}

// validateContributeURL accepts an empty value or an absolute HTTPS URL to a public host without
// credentials, query string, or fragment; it is surfaced to users as a link and used as an intake
// base URL, so anything else rejects the manifest.
func validateContributeURL(raw string) error {
	_, err := parseManifestContributeURL(raw)
	return err
}

func hasQueryOrFragment(u *url.URL, raw string) bool {
	return u.ForceQuery || u.RawQuery != "" || u.Fragment != "" || u.RawFragment != "" || strings.ContainsAny(raw, "?#")
}

// redactURL renders u without credentials, query string or fragment for logs and errors.
func redactURL(u *url.URL) string {
	if u == nil {
		return ""
	}
	clean := url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}
	return clean.String()
}
