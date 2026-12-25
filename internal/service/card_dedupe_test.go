package service

import (
	"testing"

	"billing-wallet-service/internal/provider/stripe"
)

func TestDedupeCardsChoosesWhichCopyToKeep(t *testing.T) {
	card := func(id, fingerprint string, year, created int64) stripe.Card {
		return stripe.Card{
			ID:          id,
			Fingerprint: fingerprint,
			ExpMonth:    9,
			ExpYear:     year,
			Created:     created,
		}
	}

	tests := []struct {
		name  string
		cards []stripe.Card
		want  []string
	}{
		{
			name:  "later expiry wins",
			cards: []stripe.Card{card("a", "x", 2031, 1), card("b", "x", 2030, 2)},
			want:  []string{"a"},
		},
		{
			name:  "newer wins on same expiry",
			cards: []stripe.Card{card("b", "x", 2030, 1), card("a", "x", 2030, 2)},
			want:  []string{"a"},
		},
		{
			name:  "no fingerprint is not merged",
			cards: []stripe.Card{card("a", "", 2030, 1), card("b", "", 2030, 2)},
			want:  []string{"a", "b"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			keep, _ := dedupeCards(tt.cards)
			if len(keep) != len(tt.want) {
				t.Fatalf("keep = %+v, want IDs %v", keep, tt.want)
			}
			for i, id := range tt.want {
				if keep[i].ID != id {
					t.Fatalf("keep = %+v, want IDs %v", keep, tt.want)
				}
			}
		})
	}
}
