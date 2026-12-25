package service

import (
	"testing"
	"time"
)

func TestIsCardExpired(t *testing.T) {
	now := time.Date(2026, time.June, 1, 0, 30, 0, 0, time.FixedZone("UTC+2", 2*60*60))

	tests := []struct {
		name        string
		expMonth    int64
		expYear     int64
		wantExpired bool
	}{
		{name: "previous month", expMonth: 4, expYear: 2026, wantExpired: true},
		{name: "current month", expMonth: 5, expYear: 2026},
		{name: "next month", expMonth: 6, expYear: 2026},
		{name: "previous year", expMonth: 12, expYear: 2025, wantExpired: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if expired := isCardExpired(tt.expMonth, tt.expYear, now); expired != tt.wantExpired {
				t.Errorf("isCardExpired(%d, %d, %s) = %t, want %t",
					tt.expMonth, tt.expYear, now, expired, tt.wantExpired)
			}
		})
	}
}
