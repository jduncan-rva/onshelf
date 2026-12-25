// Package taxonomy embeds and queries the canonical OpenWarnings taxonomy.
package taxonomy

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
)

//go:embed taxonomy.json
var embeddedJSON []byte

var (
	embeddedOnce sync.Once
	embeddedTax  *Taxonomy
)

// Domain describes a top-level OpenWarnings content-warning domain.
type Domain struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// Warning describes a canonical OpenWarnings content-warning entry.
type Warning struct {
	ID          string   `json:"id"`
	Domain      string   `json:"domain"`
	DomainLabel string   `json:"domain_label,omitempty"`
	Parent      string   `json:"parent,omitempty"`
	ParentLabel string   `json:"parent_label,omitempty"`
	Label       string   `json:"label"`
	Description string   `json:"description,omitempty"`
	Aliases     []string `json:"aliases,omitempty"`
	MediaTypes  []string `json:"media_types,omitempty"`
	Deprecated  bool     `json:"deprecated,omitempty"`
	ReplacedBy  string   `json:"replaced_by,omitempty"`
}

// Taxonomy holds a validated OpenWarnings taxonomy snapshot and lookup indexes.
type Taxonomy struct {
	Version  string    `json:"version"`
	Domains  []Domain  `json:"domains"`
	Warnings []Warning `json:"warnings"`

	byID           map[string]int
	byLabelOrAlias map[string]int
}

// Embedded returns the compiled-in OpenWarnings taxonomy snapshot.
func Embedded() *Taxonomy {
	embeddedOnce.Do(func() {
		tax, err := Parse(embeddedJSON)
		if err != nil {
			panic(fmt.Sprintf("openwarnings/taxonomy: invalid embedded taxonomy: %v", err))
		}
		embeddedTax = tax
	})
	return embeddedTax
}

// Parse validates and indexes a JSON-encoded OpenWarnings taxonomy document.
func Parse(data []byte) (*Taxonomy, error) {
	if len(data) == 0 {
		return nil, errors.New("taxonomy JSON is empty")
	}
	var tax Taxonomy
	if err := json.Unmarshal(data, &tax); err != nil {
		return nil, fmt.Errorf("decode taxonomy JSON: %w", err)
	}
	tax.Version = strings.TrimSpace(tax.Version)

	domainLabels, err := validateDomains(tax.Domains)
	if err != nil {
		return nil, err
	}
	if len(tax.Warnings) == 0 {
		return nil, errors.New("taxonomy has no warnings")
	}

	warningLabels, err := prepareWarnings(tax.Warnings, domainLabels)
	if err != nil {
		return nil, err
	}
	if err := resolveParents(tax.Warnings, warningLabels); err != nil {
		return nil, err
	}
	tax.byID, tax.byLabelOrAlias = buildWarningIndexes(tax.Warnings)
	return &tax, nil
}

// LookupWarning resolves a canonical warning entry for an exact label or alias
// after collapsing whitespace and lowercasing, preferring non-deprecated entries.
func (t *Taxonomy) LookupWarning(labelOrAlias string) (Warning, bool) {
	if t == nil {
		return Warning{}, false
	}
	key := normalize(labelOrAlias)
	if key == "" {
		return Warning{}, false
	}
	idx, ok := t.byLabelOrAlias[key]
	if !ok {
		return Warning{}, false
	}
	return t.Warnings[idx], true
}

// ByID returns the canonical warning entry with the given ID.
func (t *Taxonomy) ByID(id string) (Warning, bool) {
	if t == nil {
		return Warning{}, false
	}
	key := strings.TrimSpace(id)
	if key == "" {
		return Warning{}, false
	}
	idx, ok := t.byID[key]
	if !ok {
		return Warning{}, false
	}
	return t.Warnings[idx], true
}

// LookupDomain resolves the canonical domain label for an exact warning label
// or alias after collapsing whitespace and lowercasing. It returns "" if no
// matching warning exists.
func (t *Taxonomy) LookupDomain(labelOrAlias string) string {
	w, ok := t.LookupWarning(labelOrAlias)
	if !ok {
		return ""
	}
	return w.DomainLabel
}

// Search returns all canonical warnings when query is blank, or warnings whose
// label, aliases, domain label, domain ID, or warning ID match query
// case-insensitively after collapsing whitespace.
func (t *Taxonomy) Search(query string) []Warning {
	if t == nil {
		return nil
	}
	q := normalize(query)
	if q == "" {
		out := make([]Warning, len(t.Warnings))
		copy(out, t.Warnings)
		return out
	}
	var matches []Warning
	for _, w := range t.Warnings {
		if warningMatches(w, q) {
			matches = append(matches, w)
		}
	}
	return matches
}

func validateDomains(domains []Domain) (map[string]string, error) {
	if len(domains) == 0 {
		return nil, errors.New("taxonomy has no domains")
	}
	labels := make(map[string]string, len(domains))
	for i := range domains {
		domains[i].ID = strings.TrimSpace(domains[i].ID)
		domains[i].Label = strings.TrimSpace(domains[i].Label)
		domains[i].Description = strings.TrimSpace(domains[i].Description)
		if domains[i].ID == "" || domains[i].Label == "" {
			return nil, fmt.Errorf("domain[%d] is missing id or label", i)
		}
		if _, dup := labels[domains[i].ID]; dup {
			return nil, fmt.Errorf("duplicate domain id %q", domains[i].ID)
		}
		labels[domains[i].ID] = domains[i].Label
	}
	return labels, nil
}

func prepareWarnings(warnings []Warning, domainLabels map[string]string) (map[string]string, error) {
	labels := make(map[string]string, len(warnings))
	for i := range warnings {
		w := &warnings[i]
		w.ID = strings.TrimSpace(w.ID)
		w.Domain = strings.TrimSpace(w.Domain)
		w.Parent = strings.TrimSpace(w.Parent)
		w.Label = strings.TrimSpace(w.Label)
		w.Description = strings.TrimSpace(w.Description)
		w.ReplacedBy = strings.TrimSpace(w.ReplacedBy)
		w.Aliases = cleanStrings(w.Aliases)
		w.MediaTypes = cleanStrings(w.MediaTypes)

		if w.ID == "" || w.Domain == "" || w.Label == "" {
			return nil, fmt.Errorf("warning[%d] is missing id, domain, or label", i)
		}
		if _, dup := labels[w.ID]; dup {
			return nil, fmt.Errorf("duplicate warning id %q", w.ID)
		}
		domainLabel, ok := domainLabels[w.Domain]
		if !ok {
			return nil, fmt.Errorf("warning %q references unknown domain %q", w.ID, w.Domain)
		}
		w.DomainLabel = domainLabel
		labels[w.ID] = w.Label
	}
	return labels, nil
}

func resolveParents(warnings []Warning, warningLabels map[string]string) error {
	for i := range warnings {
		w := &warnings[i]
		if w.Parent == "" {
			continue
		}
		if w.Parent == w.ID {
			return fmt.Errorf("warning %q cannot be its own parent", w.ID)
		}
		parentLabel, ok := warningLabels[w.Parent]
		if !ok {
			return fmt.Errorf("warning %q references unknown parent %q", w.ID, w.Parent)
		}
		w.ParentLabel = parentLabel
	}
	return nil
}

func buildWarningIndexes(warnings []Warning) (map[string]int, map[string]int) {
	byID := make(map[string]int, len(warnings))
	byLabelOrAlias := make(map[string]int, len(warnings))
	for i, w := range warnings {
		byID[w.ID] = i
	}
	indexLabelTier(byLabelOrAlias, warnings, false)
	indexAliasTier(byLabelOrAlias, warnings, false)
	indexLabelTier(byLabelOrAlias, warnings, true)
	indexAliasTier(byLabelOrAlias, warnings, true)
	return byID, byLabelOrAlias
}

func indexLabelTier(idx map[string]int, warnings []Warning, deprecated bool) {
	for i, w := range warnings {
		if w.Deprecated == deprecated {
			setIfMissing(idx, normalize(w.Label), i)
		}
	}
}

func indexAliasTier(idx map[string]int, warnings []Warning, deprecated bool) {
	for i, w := range warnings {
		if w.Deprecated != deprecated {
			continue
		}
		for _, alias := range w.Aliases {
			setIfMissing(idx, normalize(alias), i)
		}
	}
}

func setIfMissing(idx map[string]int, key string, i int) {
	if key == "" {
		return
	}
	if _, exists := idx[key]; !exists {
		idx[key] = i
	}
}

func warningMatches(w Warning, query string) bool {
	if strings.Contains(normalize(w.Label), query) ||
		strings.Contains(normalize(w.ID), query) ||
		strings.Contains(normalize(w.Domain), query) ||
		strings.Contains(normalize(w.DomainLabel), query) {
		return true
	}
	for _, alias := range w.Aliases {
		if strings.Contains(normalize(alias), query) {
			return true
		}
	}
	return false
}

func cleanStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func normalize(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}
