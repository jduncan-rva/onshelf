package library

import (
	"fmt"
	"slices"
	"strings"
)

func deriveOwnership(copies []Copy) (ownedCopies int, formats []string, absURL string) {
	formats = make([]string, 0, len(copies))
	for _, c := range copies {
		ownedCopies += c.Quantity
		if c.Format != "" {
			formats = append(formats, c.Format)
		}
		if c.Format == "audiobook" && isValidManagedAudiobookURL(c.AudiobookshelfURL) {
			if absURL == "" || c.AudiobookshelfURL < absURL {
				absURL = c.AudiobookshelfURL
			}
		}
	}
	slices.Sort(formats)
	return ownedCopies, slices.Compact(formats), absURL
}

func isValidManagedAudiobookURL(raw string) bool {
	if raw == "" {
		return false
	}
	idx := strings.LastIndex(raw, "/item/")
	if idx <= 0 {
		return false
	}
	server := raw[:idx]
	return validateCanonicalServerURL(server) == nil && validateInventoryItemURL(server, raw) == nil
}

func normalizeFormatFilter(raw string) (string, error) {
	if raw == "" {
		return "all", nil
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "all":
		return "all", nil
	case "physical":
		return "physical", nil
	case "ebook":
		return "ebook", nil
	case "audiobook":
		return "audiobook", nil
	default:
		return "", fmt.Errorf("%w: invalid format filter %q (expected all, physical, ebook, or audiobook)", ErrInvalidInput, raw)
	}
}

func formatFilterClause(format string) string {
	switch format {
	case "physical":
		return `EXISTS (SELECT 1 FROM copies c WHERE c.work_id = w.id AND ` + ownedCopy + ` AND c.format IN ('hardcover', 'paperback'))`
	case "ebook":
		return `EXISTS (SELECT 1 FROM copies c WHERE c.work_id = w.id AND ` + ownedCopy + ` AND c.format = 'ebook')`
	case "audiobook":
		return `EXISTS (SELECT 1 FROM copies c WHERE c.work_id = w.id AND ` + ownedCopy + ` AND c.format = 'audiobook')`
	default:
		return ""
	}
}

func normalizeProviderFilter(raw string) (string, error) {
	if raw == "" {
		return "all", nil
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "all":
		return "all", nil
	case ProviderKindle:
		return ProviderKindle, nil
	default:
		return "", fmt.Errorf("%w: invalid provider filter %q (expected all or kindle)", ErrInvalidInput, raw)
	}
}

func providerFilterClause(provider string) string {
	if provider == ProviderKindle {
		return `EXISTS (SELECT 1 FROM copies c WHERE c.work_id = w.id AND ` + ownedCopy + ` AND c.provider = 'kindle')`
	}
	return ""
}

func classifyOwnedFormats(formats []string) (physical, audio, ebook, other bool) {
	for _, f := range formats {
		switch f {
		case "hardcover", "paperback":
			physical = true
		case "audiobook":
			audio = true
		case "ebook":
			ebook = true
		default:
			other = true
		}
	}
	return physical, audio, ebook, other
}

func ownedLabel(formats []string) string {
	physical, audio, ebook, other := classifyOwnedFormats(formats)
	if audio && !physical && !ebook && !other {
		return "Owned (audiobook only)"
	}
	parts := make([]string, 0, 4)
	for _, item := range []struct {
		present bool
		label   string
	}{
		{physical, "print"},
		{audio, "audiobook"},
		{ebook, "ebook"},
	} {
		if item.present {
			parts = append(parts, item.label)
		}
	}
	if len(parts) == 0 {
		return "Owned"
	}
	if other {
		parts = append(parts, "other")
	}
	if len(parts) == 1 {
		return "Owned (" + parts[0] + ")"
	}
	return "Owned (" + strings.Join(parts[:len(parts)-1], ", ") + " + " + parts[len(parts)-1] + ")"
}

func verdictForOwnership(owned bool, ownedFormats []string, status string) (verdict, headline string) {
	if owned {
		label := ownedLabel(ownedFormats)
		switch status {
		case "reading":
			return "owned_reading", label + " · Currently reading"
		case "read":
			return "owned_read", label + " · Already read"
		case "dnf":
			return "owned_unread", label + " · Marked DNF"
		case "tbr":
			return "owned_unread", label + " · Unread (on your TBR)"
		default:
			return "owned_unread", label + " · Unread"
		}
	}
	switch status {
	case "tbr":
		return "not_owned_tbr", "Not owned · On your TBR"
	case "reading":
		return "not_owned_tbr", "Not owned · Currently reading"
	case "read":
		return "not_owned_read", "Not owned · Already read"
	case "dnf":
		return "not_owned_read", "Not owned · Marked DNF"
	default:
		return "not_in_library", "Not owned · Not on your shelf"
	}
}
