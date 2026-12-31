package audiobookshelf

import (
	"sort"
	"testing"
)

func TestDedupeEligibleProgressOrdersWinnersByUpstreamPosition(t *testing.T) {
	t.Parallel()
	ts := func(v int64) *unixMilli { m := unixMilli(v); return &m }
	// A(old), B(new), A(new) with the new A and B timestamps tied.
	entries := []ProgressEntry{
		{LibraryItemID: "li_a", Progress: 0.3, LastUpdate: ts(100)},
		{LibraryItemID: "li_b", Progress: 0.5, LastUpdate: ts(500)},
		{LibraryItemID: "li_a", Progress: 1, IsFinished: true, LastUpdate: ts(500)},
	}
	const canonicalURL = "https://abs.example"
	got := dedupeEligibleProgress(canonicalURL, "u1", entries)
	wantKeyA := DeriveSourceKey(canonicalURL, "u1", "li_a")
	wantKeyB := DeriveSourceKey(canonicalURL, "u1", "li_b")
	if len(got) != 2 || got[0].sourceKey != wantKeyB || got[1].sourceKey != wantKeyA {
		t.Fatalf("dedupe order = %+v, want [B, A]", got)
	}
	if got[1].entry.Progress != 1 || !got[1].entry.IsFinished {
		t.Fatalf("A winner = %+v, want newest finished entry", got[1].entry)
	}

	// Mirror syncUnimportedRuns' stable newest-first sort: the equal-timestamp tie imports B then A.
	sort.SliceStable(got, func(i, j int) bool {
		return progressSortTimestamp(got[i].entry) > progressSortTimestamp(got[j].entry)
	})
	if got[0].sourceKey != wantKeyB || got[1].sourceKey != wantKeyA {
		t.Fatalf("import order = [%s, %s], want [B, A]", got[0].sourceKey, got[1].sourceKey)
	}
}
