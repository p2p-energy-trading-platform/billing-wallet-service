package service

import "billing-wallet-service/internal/provider/stripe"

// dedupeCards keeps one card per fingerprint and returns the other copies.
func dedupeCards(cards []stripe.Card) (keep, extra []stripe.Card) {
	index := map[string]int{}
	for _, c := range cards {
		i, seen := index[c.Fingerprint]
		if c.Fingerprint == "" || !seen {
			index[c.Fingerprint] = len(keep)
			keep = append(keep, c)
			continue
		}
		if better(c, keep[i]) {
			extra = append(extra, keep[i])
			keep[i] = c
		} else {
			extra = append(extra, c)
		}
	}
	return keep, extra
}

// better prefers the later expiry, then the newer copy. The ID breaks ties,
// so concurrent requests always keep the same card.
func better(a, b stripe.Card) bool {
	ae, be := a.ExpYear*12+a.ExpMonth, b.ExpYear*12+b.ExpMonth
	if ae != be {
		return ae > be
	}
	if a.Created != b.Created {
		return a.Created > b.Created
	}
	return a.ID > b.ID
}
