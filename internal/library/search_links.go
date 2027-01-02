package library

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// MaxHouseholdSearchLinks caps the number of configured household search links.
const MaxHouseholdSearchLinks = 5

// HouseholdSearchLink is an admin-configured external search link template.
type HouseholdSearchLink struct {
	Label       string `json:"label"`
	URLTemplate string `json:"url_template"`
	CopyISBN    bool   `json:"copy_isbn"`
	OwnedOnly   bool   `json:"owned_only"`
}

var searchLinkSampleReplacer = strings.NewReplacer(
	"{query}", url.PathEscape("Project Hail Mary Andy Weir"),
	"{title}", url.PathEscape("Project Hail Mary"),
	"{author}", url.PathEscape("Andy Weir"),
	"{isbn}", "9780593135204",
)

func normalizeHouseholdSearchLink(index int, link HouseholdSearchLink) (HouseholdSearchLink, error) {
	label := strings.TrimSpace(link.Label)
	if label == "" {
		return HouseholdSearchLink{}, fmt.Errorf("%w: link %d label must not be empty", ErrInvalidInput, index+1)
	}
	tmpl := strings.TrimSpace(link.URLTemplate)
	if tmpl == "" {
		return HouseholdSearchLink{}, fmt.Errorf("%w: link %d url_template must not be empty", ErrInvalidInput, index+1)
	}
	sample := searchLinkSampleReplacer.Replace(tmpl)
	u, err := url.Parse(sample)
	if err != nil {
		return HouseholdSearchLink{}, fmt.Errorf("%w: link %d url_template is not a valid URL: %v", ErrInvalidInput, index+1, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return HouseholdSearchLink{}, fmt.Errorf("%w: link %d url_template must use http:// or https://", ErrInvalidInput, index+1)
	}
	if u.Host == "" || u.Hostname() == "" {
		return HouseholdSearchLink{}, fmt.Errorf("%w: link %d url_template must include a host", ErrInvalidInput, index+1)
	}
	if port := u.Port(); port != "" {
		if p, err := strconv.Atoi(port); err != nil || p < 0 || p > 65535 {
			return HouseholdSearchLink{}, fmt.Errorf("%w: link %d url_template port must be between 0 and 65535", ErrInvalidInput, index+1)
		}
	}
	if u.RawQuery != "" {
		if _, err := url.QueryUnescape(u.RawQuery); err != nil {
			return HouseholdSearchLink{}, fmt.Errorf("%w: link %d url_template has an invalid query escape: %v", ErrInvalidInput, index+1, err)
		}
	}
	return HouseholdSearchLink{
		Label:       label,
		URLTemplate: tmpl,
		CopyISBN:    link.CopyISBN,
		OwnedOnly:   link.OwnedOnly,
	}, nil
}

// ListHouseholdSearchLinks returns the ordered household external search links.
func (s *Store) ListHouseholdSearchLinks(ctx context.Context) ([]HouseholdSearchLink, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT label, url_template, copy_isbn, owned_only FROM household_search_links ORDER BY position ASC`)
	if err != nil {
		return nil, fmt.Errorf("list household search links: %w", err)
	}
	defer rows.Close()

	links := []HouseholdSearchLink{}
	for rows.Next() {
		var link HouseholdSearchLink
		if err := rows.Scan(&link.Label, &link.URLTemplate, &link.CopyISBN, &link.OwnedOnly); err != nil {
			return nil, fmt.Errorf("scan household search link: %w", err)
		}
		links = append(links, link)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list household search links: %w", err)
	}
	return links, nil
}

// SetHouseholdSearchLinks validates and atomically replaces the household external search links.
func (s *Store) SetHouseholdSearchLinks(ctx context.Context, links []HouseholdSearchLink) ([]HouseholdSearchLink, error) {
	if len(links) > MaxHouseholdSearchLinks {
		return nil, fmt.Errorf("%w: at most %d household search links are allowed", ErrInvalidInput, MaxHouseholdSearchLinks)
	}
	normalized := make([]HouseholdSearchLink, len(links))
	for i, link := range links {
		clean, err := normalizeHouseholdSearchLink(i, link)
		if err != nil {
			return nil, err
		}
		normalized[i] = clean
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin replace household search links: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `DELETE FROM household_search_links`); err != nil {
		return nil, fmt.Errorf("clear household search links: %w", err)
	}
	updatedAt := s.now().UnixMilli()
	for i, link := range normalized {
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO household_search_links (position, label, url_template, copy_isbn, owned_only, updated_at) VALUES (?, ?, ?, ?, ?, ?)`,
			i+1, link.Label, link.URLTemplate, link.CopyISBN, link.OwnedOnly, updatedAt,
		); err != nil {
			return nil, fmt.Errorf("insert household search link %d: %w", i+1, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit household search links: %w", err)
	}
	return normalized, nil
}
