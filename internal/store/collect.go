package store

import "context"

const (
	// PageSize is the most both providers return in one page.
	PageSize = 1000
	// MaxListBytes is where collecting stops; the page that crosses it is
	// kept whole (design §7.6 has the worst case).
	MaxListBytes = 4 << 20
	// spareRequests allows for short and empty pages.
	spareRequests = 20
)

// Budget bounds one collected list.
type Budget struct {
	Entries  int // max_entries
	Requests int
}

// NewBudget is the budget for a call that asked for entries, under the
// configured list maximum.
func NewBudget(entries, listMax int) Budget {
	return Budget{Entries: entries, Requests: (listMax+PageSize-1)/PageSize + spareRequests}
}

// Collect fetches pages from token on until there are no more or the budget is
// used, and returns upstream's token for what remains, "" when nothing does.
// fetch gets the token and the most entries to ask for, and returns how many
// entries and bytes it added. Pages are never cut: upstream's tokens stand
// between pages, so the rest of a cut page could not be reached.
func Collect(ctx context.Context, b Budget, token string, fetch func(ctx context.Context, token string, max int) (entries, bytes int, next string, err error)) (string, error) {
	entries, bytes := 0, 0
	for range b.Requests {
		n, size, next, err := fetch(ctx, token, min(b.Entries-entries, PageSize))
		if err != nil {
			return "", err
		}
		entries, bytes, token = entries+n, bytes+size, next
		if next == "" || entries >= b.Entries || bytes > MaxListBytes {
			break
		}
	}
	return token, nil
}
