package store

import (
	"errors"

	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/bucket-mcp/internal/toolerr"
)

// Ranged reports whether q narrows the list to a key range.
func (q ListQuery) Ranged() bool { return q.After != "" || q.Before != "" }

// Within cuts a page upstream sent down to q's key range. At the first key
// past the end the list is over, so there is no next page: that rests on the
// order, and a page out of order is refused, because stopping in one would
// lose entries without a word.
func (q ListQuery) Within(p Page) (Page, error) {
	if !q.Ranged() {
		return p, nil
	}
	var kept []Entry
	last := ""
	for i, e := range p.Entries {
		// Upstream was asked to start at After, so nothing comes before it.
		if i > 0 && e.Key <= last || e.Key < q.After {
			return Page{}, outOfOrder
		}
		last = e.Key
		if q.Before != "" && e.Key >= q.Before {
			p.Next = ""
			continue // the rest is still checked for its order
		}
		if e.Key != q.After {
			kept = append(kept, e)
		}
	}
	p.Entries = kept
	return p, nil
}

var outOfOrder = mcptool.NewError(toolerr.CodeUpstreamError, "the provider's list is not in the order of its keys, so it cannot be gone through by key")

// OutOfOrder is the refusal of a list whose keys do not ascend.
func OutOfOrder() error { return outOfOrder }

// IsOutOfOrder tells that refusal from other upstream errors, which errors.Is
// does not: it goes by the code.
func IsOutOfOrder(err error) bool {
	var e *mcptool.Error
	return errors.As(err, &e) && e == outOfOrder
}

// NoRange is the refusal of a key range by ListVersions, which no tool sends.
func NoRange() error {
	return mcptool.NewError(toolerr.CodeInternalError, "a key range was asked of a list of versions")
}
