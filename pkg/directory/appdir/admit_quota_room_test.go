package appdir

import "testing"

func TestQuotaRoom(t *testing.T) {
	for _, tc := range []struct {
		name                                    string
		orgLimit, orgHeld, appLimit, appHeld, w int
	}{
		{"no limits", 0, 5, 0, 5, -1},
		{"org limit only", 3, 1, 0, 9, 2},
		{"app limit only", 0, 9, 2, 1, 1},
		{"tighter of both", 5, 1, 2, 1, 1},
		{"reached", 1, 1, 0, 0, 0},
		{"over (limit lowered)", 1, 3, 0, 0, 0},
	} {
		if got := quotaRoom(tc.orgLimit, tc.orgHeld, tc.appLimit, tc.appHeld); got != tc.w {
			t.Fatalf("%s: quotaRoom = %d, want %d", tc.name, got, tc.w)
		}
	}
}
