package library

import "testing"

func TestNormalizeASIN(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		" b00abc1234 ": "B00ABC1234",
		"B0123456789":  "", // 11 chars
		"B00ABC123":    "", // 9 chars
		"BABCDEFGHI":   "", // no digit
		"A00ABC1234":   "", // no leading B
		"B00ABC-234":   "",
		"0441172717":   "", // ISBN-10
		"":             "",
	} {
		got, ok := NormalizeASIN(raw)
		if got != want || ok != (want != "") {
			t.Errorf("NormalizeASIN(%q) = (%q, %v), want %q", raw, got, ok, want)
		}
	}
}
