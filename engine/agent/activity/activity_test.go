package activity

import "testing"

// Given config values at, below, above, and beyond the tail-bytes
// bounds, When clampTailBytes clamps each, Then non-positive values
// yield TailBytesDefault, in-range values pass through, and oversize
// values cap at TailBytesMax. (Moved from internal/agent/activity_test.go
// when the seam was extracted, spec F1 — the bounds are seam policy, so
// the pin lives with the code; cases and expectations unchanged.)
func TestClampTailBytes(t *testing.T) {
	cases := []struct{ in, want int }{
		{0, TailBytesDefault},
		{-5, TailBytesDefault},
		{100, 100},
		{TailBytesMax, TailBytesMax},
		{TailBytesMax + 1, TailBytesMax},
		{1 << 20, TailBytesMax},
	}
	for _, tc := range cases {
		if got := clampTailBytes(tc.in); got != tc.want {
			t.Errorf("clampTailBytes(%d) = %d, want %d", tc.in, got, tc.want)
		}
	}
}
