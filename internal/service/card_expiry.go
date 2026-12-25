package service

import "time"

func isCardExpired(expMonth, expYear int64, now time.Time) bool {
	now = now.UTC()
	currentYear := int64(now.Year())
	currentMonth := int64(now.Month())
	return expYear < currentYear || (expYear == currentYear && expMonth < currentMonth)
}
