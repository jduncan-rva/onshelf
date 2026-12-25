package taxonomy

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

func TestEmbeddedSnapshotIntegrity(t *testing.T) {
	t.Parallel()

	const wantSHA256 = "23f068961557ce29fd4124598093c991d10af6a633cce6ab096a9e535985bb82"
	const wantBytes = 66877

	if len(embeddedJSON) != wantBytes {
		t.Fatalf("embedded taxonomy.json size = %d, want %d", len(embeddedJSON), wantBytes)
	}
	sum := sha256.Sum256(embeddedJSON)
	if got := hex.EncodeToString(sum[:]); got != wantSHA256 {
		t.Fatalf("embedded taxonomy.json sha256 = %s, want %s", got, wantSHA256)
	}

	tax := Embedded()
	if tax.Version != "0.1.0" {
		t.Fatalf("version = %q, want %q", tax.Version, "0.1.0")
	}
	if len(tax.Domains) != 12 {
		t.Fatalf("len(Domains) = %d, want 12", len(tax.Domains))
	}
	if len(tax.Warnings) != 193 {
		t.Fatalf("len(Warnings) = %d, want 193", len(tax.Warnings))
	}

	parentCount := 0
	for _, w := range tax.Warnings {
		if w.DomainLabel == "" {
			t.Fatalf("warning %q has empty DomainLabel", w.ID)
		}
		if w.Parent != "" {
			parentCount++
			if w.ParentLabel == "" {
				t.Fatalf("warning %q has Parent %q but empty ParentLabel", w.ID, w.Parent)
			}
		}
	}
	if parentCount == 0 {
		t.Fatal("expected at least one warning with a resolved parent")
	}
}

func TestParentRollupResolution(t *testing.T) {
	t.Parallel()

	tax := Embedded()
	var found *Warning
	for i := range tax.Warnings {
		if tax.Warnings[i].ID == "animals.dog-death" {
			found = &tax.Warnings[i]
			break
		}
	}
	if found == nil {
		t.Fatal("warning animals.dog-death not found")
	}
	if found.DomainLabel != "Animals" {
		t.Fatalf("DomainLabel = %q, want %q", found.DomainLabel, "Animals")
	}
	if found.Parent != "animals.death" || found.ParentLabel != "Animal death" {
		t.Fatalf("parent = (%q, %q), want (%q, %q)", found.Parent, found.ParentLabel, "animals.death", "Animal death")
	}
}

func TestLookupDomain(t *testing.T) {
	t.Parallel()

	tax := Embedded()
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "exact label", input: "Animal death", want: "Animals"},
		{name: "label normalized", input: "  ANIMAL\t\nDEATH  ", want: "Animals"},
		{name: "alias", input: "puppy dies", want: "Animals"},
		{name: "alias normalized", input: "  A  Dog\tDies ", want: "Animals"},
		{name: "unknown", input: "totally custom warning", want: ""},
		{name: "blank", input: "   ", want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tax.LookupDomain(tc.input); got != tc.want {
				t.Fatalf("LookupDomain(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}

	var nilTax *Taxonomy
	if got := nilTax.LookupDomain("Animal death"); got != "" {
		t.Fatalf("nil LookupDomain = %q, want empty", got)
	}
}

func TestLookupWarningAndByID(t *testing.T) {
	t.Parallel()

	tax := Embedded()
	tests := []struct {
		name   string
		input  string
		wantID string
		wantOK bool
	}{
		{name: "exact label", input: "Animal death", wantID: "animals.death", wantOK: true},
		{name: "label normalized", input: "  ANIMAL\t\nDEATH  ", wantID: "animals.death", wantOK: true},
		{name: "alias", input: "puppy dies", wantID: "animals.dog-death", wantOK: true},
		{name: "alias normalized", input: "  A  Dog\tDies ", wantID: "animals.dog-death", wantOK: true},
		{name: "unknown", input: "totally custom warning", wantOK: false},
		{name: "blank", input: "   ", wantOK: false},
	}
	for _, tc := range tests {
		t.Run("LookupWarning/"+tc.name, func(t *testing.T) {
			got, ok := tax.LookupWarning(tc.input)
			if ok != tc.wantOK || got.ID != tc.wantID {
				t.Fatalf("LookupWarning(%q) = (%q, %v), want (%q, %v)", tc.input, got.ID, ok, tc.wantID, tc.wantOK)
			}
		})
	}

	if got, ok := tax.ByID("animals.dog-death"); !ok || got.Label != "Dog death" || got.DomainLabel != "Animals" {
		t.Fatalf("ByID(animals.dog-death) = (%+v, %v)", got, ok)
	}
	if got, ok := tax.ByID("  animals.dog-death  "); !ok || got.ID != "animals.dog-death" {
		t.Fatalf("ByID trimmed = (%+v, %v)", got, ok)
	}
	if _, ok := tax.ByID("animals.unknown"); ok {
		t.Fatal("ByID(animals.unknown) unexpectedly succeeded")
	}
	if _, ok := tax.ByID("   "); ok {
		t.Fatal("ByID(blank) unexpectedly succeeded")
	}

	// Non-deprecated label/alias entries take precedence over deprecated entries.
	custom, err := Parse([]byte(`{
		"version": "1",
		"domains": [{"id": "d", "label": "Domain"}],
		"warnings": [
			{"id": "old.term", "domain": "d", "label": "Shared Label", "aliases": ["Old Alias"], "deprecated": true, "replaced_by": "new.term"},
			{"id": "new.term", "domain": "d", "label": "Current Label", "aliases": ["shared label"]},
			{"id": "alias.term", "domain": "d", "label": "Alias Holder", "aliases": ["Only Deprecated Label"]},
			{"id": "dep.only", "domain": "d", "label": "Only Deprecated Label", "deprecated": true},
			{"id": "dep.fallback", "domain": "d", "label": "Fallback Term", "deprecated": true}
		]
	}`))
	if err != nil {
		t.Fatalf("Parse custom taxonomy: %v", err)
	}
	if got, ok := custom.LookupWarning("  SHARED\tLABEL "); !ok || got.ID != "new.term" {
		t.Fatalf("LookupWarning(shared label) = (%q, %v), want (new.term, true)", got.ID, ok)
	}
	if got, ok := custom.LookupWarning("only deprecated label"); !ok || got.ID != "alias.term" {
		t.Fatalf("LookupWarning(only deprecated label) = (%q, %v), want (alias.term, true)", got.ID, ok)
	}
	if got, ok := custom.LookupWarning("fallback term"); !ok || got.ID != "dep.fallback" {
		t.Fatalf("LookupWarning(fallback term) = (%q, %v), want (dep.fallback, true)", got.ID, ok)
	}
	if got, ok := custom.ByID("old.term"); !ok || !got.Deprecated {
		t.Fatalf("ByID(old.term) = (%+v, %v), want deprecated entry", got, ok)
	}

	var nilTax *Taxonomy
	if _, ok := nilTax.LookupWarning("Animal death"); ok {
		t.Fatal("nil LookupWarning unexpectedly succeeded")
	}
	if _, ok := nilTax.ByID("animals.dog-death"); ok {
		t.Fatal("nil ByID unexpectedly succeeded")
	}
}

func TestSearch(t *testing.T) {
	t.Parallel()

	tax := Embedded()
	all := tax.Search("  \t ")
	if len(all) != len(tax.Warnings) {
		t.Fatalf("blank Search returned %d warnings, want %d", len(all), len(tax.Warnings))
	}
	all[0].Label = "mutated"
	if tax.Warnings[0].Label == "mutated" {
		t.Fatal("blank Search returned backing slice instead of a copy")
	}

	if got := tax.Search("DOG   DEATH"); !containsID(got, "animals.dog-death") {
		t.Fatal("label search did not match animals.dog-death")
	}
	if got := tax.Search("puppy dies"); !containsID(got, "animals.dog-death") {
		t.Fatal("alias search did not match animals.dog-death")
	}
	if got := tax.Search("animals.dog-death"); len(got) != 1 || got[0].ID != "animals.dog-death" {
		t.Fatalf("id search got %d results, want exactly animals.dog-death", len(got))
	}
	if got := tax.Search("mental-health"); len(got) == 0 {
		t.Fatal("domain id search returned no results for mental-health")
	}
	if got := tax.Search("Mental Health & Self-Harm"); len(got) == 0 {
		t.Fatal("domain label search returned no results for Mental Health & Self-Harm")
	}
	if got := tax.Search("no-such-warning-xyzzy"); len(got) != 0 {
		t.Fatalf("unmatched search returned %d results, want 0", len(got))
	}

	var nilTax *Taxonomy
	if got := nilTax.Search("death"); got != nil {
		t.Fatalf("nil Search = %v, want nil", got)
	}
}

func TestParseRejectsInvalidInput(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		raw  string
	}{
		{name: "empty", raw: ""},
		{name: "bad json", raw: "{"},
		{name: "no domains", raw: `{"version":"1","domains":[],"warnings":[{"id":"a","domain":"d","label":"A"}]}`},
		{name: "domain missing label", raw: `{"domains":[{"id":"d"}],"warnings":[{"id":"a","domain":"d","label":"A"}]}`},
		{name: "duplicate domain id", raw: `{"domains":[{"id":"d","label":"D"},{"id":"d","label":"D2"}],"warnings":[{"id":"a","domain":"d","label":"A"}]}`},
		{name: "no warnings", raw: `{"domains":[{"id":"d","label":"D"}],"warnings":[]}`},
		{name: "warning missing label", raw: `{"domains":[{"id":"d","label":"D"}],"warnings":[{"id":"a","domain":"d"}]}`},
		{name: "duplicate warning id", raw: `{"domains":[{"id":"d","label":"D"}],"warnings":[{"id":"a","domain":"d","label":"A"},{"id":"a","domain":"d","label":"B"}]}`},
		{name: "unknown domain", raw: `{"domains":[{"id":"d","label":"D"}],"warnings":[{"id":"a","domain":"missing","label":"A"}]}`},
		{name: "self parent", raw: `{"domains":[{"id":"d","label":"D"}],"warnings":[{"id":"a","domain":"d","parent":"a","label":"A"}]}`},
		{name: "unknown parent", raw: `{"domains":[{"id":"d","label":"D"}],"warnings":[{"id":"a","domain":"d","parent":"missing","label":"A"}]}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Parse([]byte(tc.raw)); err == nil {
				t.Fatalf("Parse(%s) succeeded, want error", tc.name)
			}
		})
	}
}

func containsID(warnings []Warning, id string) bool {
	for _, w := range warnings {
		if w.ID == id {
			return true
		}
	}
	return false
}
