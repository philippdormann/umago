package api

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// Page sizes shared by the list endpoints: callers may ask for less, never
// for more than the endpoint's maximum.
const (
	// maxPageSize is the hard cap for analytics lists.
	maxPageSize = 500
	// maxJourneyPageSize caps journey paths: a report folds every raw
	// pageview in the window, so wider pages cost real work.
	maxJourneyPageSize = 100
)

// page is one slice of a list endpoint's result: at most limit rows
// starting offset rows in.
type page struct {
	limit  int
	offset int
}

// parsePage reads limit and cursor from a query. limit defaults to def and
// must be 1-max; cursor is the opaque next_cursor of an earlier response.
func parsePage(q url.Values, def, max int) (page, error) {
	p := page{limit: def}
	if v := strings.TrimSpace(q.Get("limit")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > max {
			return page{}, fmt.Errorf("limit must be 1-%d", max)
		}
		p.limit = n
	}
	if v := strings.TrimSpace(q.Get("cursor")); v != "" {
		off, err := decodeCursor(v)
		if err != nil {
			return page{}, errors.New("cursor is invalid")
		}
		// Deep offsets still pay the full aggregation/sort before
		// returning an empty page; bound them like the page size.
		if off > 100_000 {
			return page{}, errors.New("cursor is out of range")
		}
		p.offset = off
	}
	return p, nil
}

// next returns the cursor for the page after n rows, or "" when the list
// is exhausted. A full page always offers a cursor; the page it points at
// may still be empty when the list ended exactly on the boundary.
func (p page) next(n int) string {
	if n < p.limit {
		return ""
	}
	return encodeCursor(p.offset + n)
}

// addNext puts next_cursor into a response body when another page follows.
func (p page) addNext(body map[string]any, n int) map[string]any {
	if c := p.next(n); c != "" {
		body["next_cursor"] = c
	}
	return body
}

// encodeCursor turns an offset into an opaque token. Clients must treat it
// as opaque and only ever pass it back unchanged.
func encodeCursor(offset int) string {
	return base64.RawURLEncoding.EncodeToString([]byte("o:" + strconv.Itoa(offset)))
}

// decodeCursor parses a token produced by encodeCursor.
func decodeCursor(s string) (int, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return 0, err
	}
	rest, ok := strings.CutPrefix(string(b), "o:")
	if !ok {
		return 0, errors.New("bad cursor")
	}
	n, err := strconv.Atoi(rest)
	if err != nil || n < 0 {
		return 0, errors.New("bad cursor")
	}
	return n, nil
}
