// Package export renders a caller's visible library as a StoryGraph-shaped CSV
// or a lossless versioned JSON backup.
package export

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jduncan-rva/onshelf/internal/auth"
	"github.com/jduncan-rva/onshelf/internal/library"
)

var csvHeaders = []string{
	"Title", "Authors", "Contributors", "ISBN/UID", "Format", "Read Status", "Date Added",
	"Last Date Read", "Dates Read", "Read Count", "Moods", "Pace",
	"Character- or Plot-Driven?", "Strong Character Development?", "Loveable Characters?",
	"Diverse Characters?", "Flawed Characters?", "Star Rating", "Review", "Content Warnings",
	"Content Warning Description", "Tags", "Owned?",
}

var statusNames = map[string]string{
	"tbr": "to-read", "reading": "currently-reading", "read": "read", "dnf": "did-not-finish",
}

// StoryGraphCSV writes the caller's library as a UTF-8 (BOM) StoryGraph CSV.
// Cells that a spreadsheet could read as formulas get a leading apostrophe
// (importer.ImportStoryGraphCSV reverses it); the Reflection is exported as
// "Review" and private notes are not part of the StoryGraph shape.
func StoryGraphCSV(ctx context.Context, store *library.Store, userID string, w io.Writer) error {
	works, err := store.ExportWorks(ctx, userID)
	if err != nil {
		return fmt.Errorf("export works: %w", err)
	}
	if _, err := io.WriteString(w, "\xEF\xBB\xBF"); err != nil {
		return err
	}
	cw := csv.NewWriter(w)
	if err := cw.Write(csvHeaders); err != nil {
		return err
	}
	for _, d := range works {
		if err := cw.Write(neutralizeRow(csvRow(d))); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

var formulaLead = regexp.MustCompile(`^'*[=+\-@\t\r]`)

// neutralizeRow prepends one ' to every cell matching ^'*[=+-@\t\r].
func neutralizeRow(row []string) []string {
	for i, c := range row {
		if formulaLead.MatchString(c) {
			row[i] = "'" + c
		}
	}
	return row
}

func csvRow(d library.WorkDetail) []string {
	authors, contributors := splitAuthors(d.Authors)
	dates, lastRead, finished := summarizeRuns(d.ReadRuns)
	rating := ""
	if d.UserBook.Rating != nil {
		rating = strconv.FormatFloat(*d.UserBook.Rating, 'f', -1, 64)
	}
	owned := "No"
	if d.Owned {
		owned = "Yes"
	}
	moods, pace := d.UserBook.LegacyMoodPace()
	contentWarnings, contentWarningDesc := formatContentWarnings(d.ContentWarnings)
	return []string{
		d.Title, strings.Join(authors, ", "), strings.Join(contributors, ", "), d.PrimaryISBN,
		exportFormat(d), statusNames[d.UserBook.Status], csvDate(d.UserBook.DateAdded),
		csvDate(lastRead), strings.Join(dates, ", "), strconv.Itoa(finished),
		strings.Join(moods, ", "), pace, "", "", "", "", "",
		rating, d.UserBook.Reflection, contentWarnings, contentWarningDesc, strings.Join(d.UserBook.Tags, ", "), owned,
	}
}

func formatContentWarnings(warnings []library.ContentWarning) (labels, description string) {
	if len(warnings) == 0 {
		return "", ""
	}
	var graphic, moderate, minor, unset []string
	seenNotes := make(map[string]bool)
	var notes []string
	for _, cw := range warnings {
		if label := strings.TrimSpace(cw.Label); label != "" {
			switch cw.Severity {
			case "graphic":
				graphic = append(graphic, label)
			case "moderate":
				moderate = append(moderate, label)
			case "minor":
				minor = append(minor, label)
			default:
				unset = append(unset, label)
			}
		}
		if note := strings.TrimSpace(cw.Note); note != "" && !seenNotes[note] {
			seenNotes[note] = true
			notes = append(notes, note)
		}
	}
	var groups []string
	for _, g := range []struct {
		prefix string
		labels []string
	}{
		{"Graphic: ", graphic},
		{"Moderate: ", moderate},
		{"Minor: ", minor},
		{"", unset},
	} {
		if len(g.labels) > 0 {
			groups = append(groups, g.prefix+strings.Join(g.labels, ", "))
		}
	}
	return strings.Join(groups, "; "), capNote(strings.Join(notes, " "))
}

// capNote truncates a joined description to the work_content_warnings note
// limit by runes, so the re-import of a multi-warning work never exceeds it.
func capNote(s string) string {
	runes := []rune(s)
	if len(runes) <= library.MaxContentWarningNoteRunes {
		return s
	}
	return strings.TrimSpace(string(runes[:library.MaxContentWarningNoteRunes]))
}

func splitAuthors(refs []library.AuthorRef) (authors, contributors []string) {
	for _, a := range refs {
		if a.Role == "" || a.Role == "author" {
			authors = append(authors, a.Name)
		} else {
			contributors = append(contributors, a.Name)
		}
	}
	return authors, contributors
}

// exportFormat is the first known format across the caller's runs (newest
// first), then the editions; "" when nothing known exists.
func exportFormat(d library.WorkDetail) string {
	for _, r := range d.ReadRuns {
		if isKnownFormat(r.Format) {
			return r.Format
		}
	}
	for _, e := range d.Editions {
		if isKnownFormat(e.Format) {
			return e.Format
		}
	}
	return ""
}

func isKnownFormat(f string) bool { return f != "" && f != "unknown" }

// summarizeRuns returns Dates Read entries (oldest first), the latest
// finished date, and the finished-run count. Runs arrive newest first.
func summarizeRuns(runs []library.ReadRun) (dates []string, lastRead string, finished int) {
	for i := len(runs) - 1; i >= 0; i-- {
		r := runs[i]
		if d := runDates(r); d != "" {
			dates = append(dates, d)
		}
		if r.Status == "finished" {
			finished++
		}
		if r.FinishedAt > lastRead {
			lastRead = r.FinishedAt
		}
	}
	return dates, lastRead, finished
}

func runDates(r library.ReadRun) string {
	switch {
	case r.StartedAt != "" && r.FinishedAt != "":
		return csvDate(r.StartedAt) + "-" + csvDate(r.FinishedAt)
	case r.StartedAt != "":
		return csvDate(r.StartedAt)
	default:
		return csvDate(r.FinishedAt)
	}
}

func csvDate(s string) string { return strings.ReplaceAll(s, "-", "/") }

type backupUser struct {
	ID          string `json:"id"`
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
}

// BackupDocument is the versioned JSON backup envelope.
type BackupDocument struct {
	Format     string               `json:"format"`
	Version    int                  `json:"version"`
	ExportedAt string               `json:"exported_at"`
	User       backupUser           `json:"user"`
	Works      []library.WorkDetail `json:"works"`
}

// JSONBackup writes the caller's visible library, including private notes, as
// an indented JSON backup. No credentials or session data are included.
func JSONBackup(ctx context.Context, store *library.Store, user auth.User, w io.Writer) error {
	works, err := store.ExportWorks(ctx, user.ID)
	if err != nil {
		return fmt.Errorf("export works: %w", err)
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(BackupDocument{
		Format:     "onshelf-backup",
		Version:    1,
		ExportedAt: time.Now().UTC().Format(time.RFC3339),
		User:       backupUser{ID: user.ID, Email: user.Email, DisplayName: user.DisplayName},
		Works:      works,
	})
}
