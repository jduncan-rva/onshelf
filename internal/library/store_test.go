package library

import (
	"math"
	"testing"
)

func TestFormatPositionLabel(t *testing.T) {
	t.Parallel()

	ptr := func(v float64) *float64 { return &v }

	tests := []struct {
		name string
		pos  *float64
		want string
	}{
		{name: "nil", pos: nil, want: ""},
		{name: "zero", pos: ptr(0), want: "0"},
		{name: "negative zero", pos: ptr(math.Copysign(0, -1)), want: "0"},
		{name: "positive whole", pos: ptr(1), want: "1"},
		{name: "negative whole", pos: ptr(-3), want: "-3"},
		{name: "positive fraction", pos: ptr(1.5), want: "1.5"},
		{name: "quarter fraction", pos: ptr(2.25), want: "2.25"},
		{name: "negative fraction", pos: ptr(-0.5), want: "-0.5"},
		{name: "exact large int64", pos: ptr(1000000000000000128), want: "1000000000000000128"},
		{name: "large positive", pos: ptr(1e20), want: "100000000000000000000"},
		{name: "large negative", pos: ptr(-1e20), want: "-100000000000000000000"},
		{name: "positive infinity", pos: ptr(math.Inf(1)), want: "+Inf"},
		{name: "negative infinity", pos: ptr(math.Inf(-1)), want: "-Inf"},
		{name: "nan", pos: ptr(math.NaN()), want: "NaN"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatPositionLabel(tc.pos); got != tc.want {
				t.Errorf("formatPositionLabel(%v) = %q, want %q", tc.pos, got, tc.want)
			}
		})
	}
}
