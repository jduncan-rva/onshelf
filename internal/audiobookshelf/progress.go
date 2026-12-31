package audiobookshelf

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/jduncan-rva/onshelf/internal/library"
)

type keyedProgress struct {
	sourceKey string
	entry     ProgressEntry
}

// dedupeEligibleProgress filters entries with isEligibleProgress and keeps the single
// winning entry per sourceKey with the highest progressSortTimestamp. Strict > keeps the
// first-seen entry on equal timestamps. The result is ordered by the upstream position of
// each winning entry (not the first-seen slot of its key), so stable sorts downstream
// break timestamp ties in upstream order.
func dedupeEligibleProgress(canonicalURL, upstreamUserID string, entries []ProgressEntry) []keyedProgress {
	type winner struct {
		pos int
		kp  keyedProgress
	}
	byKey := make(map[string]int, len(entries))
	winners := make([]winner, 0, len(entries))
	for i, p := range entries {
		if !isEligibleProgress(p) {
			continue
		}
		sourceKey := DeriveSourceKey(canonicalURL, upstreamUserID, strings.TrimSpace(p.LibraryItemID))
		if idx, exists := byKey[sourceKey]; exists {
			if progressSortTimestamp(p) > progressSortTimestamp(winners[idx].kp.entry) {
				winners[idx] = winner{pos: i, kp: keyedProgress{sourceKey: sourceKey, entry: p}}
			}
			continue
		}
		byKey[sourceKey] = len(winners)
		winners = append(winners, winner{pos: i, kp: keyedProgress{sourceKey: sourceKey, entry: p}})
	}
	sort.SliceStable(winners, func(a, b int) bool { return winners[a].pos < winners[b].pos })
	out := make([]keyedProgress, 0, len(winners))
	for _, w := range winners {
		out = append(out, w.kp)
	}
	return out
}

func progressStatusAndDates(p ProgressEntry) (status, startedAt, finishedAt string) {
	status = "reading"
	startedAt = formatUnixMilliUTC(p.StartedAt)
	if p.IsFinished {
		status = "finished"
		finishedAt = formatUnixMilliUTC(p.FinishedAt)
	}
	return status, startedAt, finishedAt
}

func progressSortTimestamp(p ProgressEntry) int64 {
	var ts int64
	for _, m := range []*unixMilli{p.LastUpdate, p.FinishedAt, p.StartedAt} {
		if m != nil && int64(*m) > ts {
			ts = int64(*m)
		}
	}
	return ts
}

func nextDurationSeconds(existing *int, progressDuration float64) *int {
	if existing != nil {
		return existing
	}
	return roundDurationSeconds(0, progressDuration)
}

func sameDurationSeconds(a, b *int) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func snapshotMatches(existing library.AudiobookRunSnapshot, status, startedAt, finishedAt string, dur *int) bool {
	return existing.Status == status &&
		existing.StartedAt == startedAt &&
		existing.FinishedAt == finishedAt &&
		sameDurationSeconds(existing.DurationSeconds, dur)
}

func isEligibleProgress(p ProgressEntry) bool {
	if strings.TrimSpace(p.LibraryItemID) == "" {
		return false
	}
	if strings.TrimSpace(p.EpisodeID) != "" {
		return false
	}
	if mt := strings.TrimSpace(p.MediaItemType); mt != "" && !strings.EqualFold(mt, "book") {
		return false
	}
	return p.IsFinished || p.Progress > 0 || p.CurrentTime > 0
}

func buildAudiobookRunInput(canonicalURL, upstreamUserID string, p ProgressEntry, item *ItemResponse) (library.AudiobookRunInput, bool, error) {
	if !strings.EqualFold(strings.TrimSpace(item.MediaType), "book") {
		return library.AudiobookRunInput{}, false, nil
	}
	if item.IsEbookOnly(p) {
		return library.AudiobookRunInput{}, false, nil
	}
	title := strings.TrimSpace(item.Media.Metadata.Title)
	if title == "" {
		return library.AudiobookRunInput{}, false, &UpstreamError{Message: "audiobookshelf item response missing title"}
	}
	status, startedAt, finishedAt := progressStatusAndDates(p)
	return library.AudiobookRunInput{
		Title:           title,
		Author:          item.PrimaryAuthor(),
		ISBN:            strings.TrimSpace(item.Media.Metadata.ISBN),
		ASIN:            strings.TrimSpace(item.Media.Metadata.ASIN),
		SourceKey:       DeriveSourceKey(canonicalURL, upstreamUserID, strings.TrimSpace(p.LibraryItemID)),
		StartedAt:       startedAt,
		FinishedAt:      finishedAt,
		Status:          status,
		DurationSeconds: roundDurationSeconds(item.Media.Duration, p.Duration),
		Series:          item.Series(),
	}, true, nil
}

func roundDurationSeconds(itemDuration, progressDuration float64) *int {
	dur := itemDuration
	if dur <= 0 {
		dur = progressDuration
	}
	if dur <= 0 {
		return nil
	}
	sec := int(math.Round(dur))
	if sec <= 0 {
		return nil
	}
	return &sec
}

// DeriveSourceKey builds an opaque, deterministic idempotency key from canonical server URL,
// authenticated upstream Audiobookshelf user ID, and library item ID.
func DeriveSourceKey(canonicalServerURL, upstreamUserID, libraryItemID string) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%d:%s|%d:%s|%d:%s",
		len(canonicalServerURL), canonicalServerURL,
		len(upstreamUserID), upstreamUserID,
		len(libraryItemID), libraryItemID,
	)
	return "abs_" + hex.EncodeToString(h.Sum(nil))
}

func sanitizeSyncError(err error) string {
	if msg, ok := knownSafeSyncError(err); ok {
		return msg
	}
	return "audiobookshelf sync failed"
}

func formatPhaseSyncError(phase string, err error) string {
	var limited *limitedSyncError
	if errors.As(err, &limited) {
		return phase + ": " + limited.Error()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return phase + ": audiobookshelf request timed out"
	}
	if msg, ok := knownSafeSyncError(err); ok {
		return phase + ": " + msg
	}
	return phase + " failed"
}

func knownSafeSyncError(err error) (string, bool) {
	var limited *limitedSyncError
	if errors.As(err, &limited) {
		return limited.Error(), true
	}
	var upErr *UpstreamError
	if errors.As(err, &upErr) && upErr.Message != "" {
		return upErr.Message, true
	}
	var safeErr *SafeError
	if errors.As(err, &safeErr) && safeErr.Message != "" {
		return safeErr.Message, true
	}
	if errors.Is(err, ErrDecrypt) {
		return "stored credentials could not be decrypted; save a new token", true
	}
	return "", false
}
