package api

import (
	"net/url"
	"testing"
)

func TestPage(t *testing.T) {
	p, err := parsePage(url.Values{}, 20, 100)
	if err != nil || p.limit != 20 || p.offset != 0 {
		t.Fatalf("defaults: %+v %v", p, err)
	}
	p, err = parsePage(url.Values{"limit": {"5"}, "cursor": {encodeCursor(10)}}, 20, 100)
	if err != nil || p.limit != 5 || p.offset != 10 {
		t.Fatalf("limit+cursor: %+v %v", p, err)
	}
	if got := p.next(5); got != encodeCursor(15) {
		t.Fatalf("full page cursor: %q", got)
	}
	if got := p.next(4); got != "" {
		t.Fatalf("short page cursor: %q", got)
	}
	for _, q := range []url.Values{
		{"limit": {"0"}},
		{"limit": {"101"}},
		{"limit": {"nope"}},
		{"cursor": {"nope"}},
	} {
		if _, err := parsePage(q, 20, 100); err == nil {
			t.Fatalf("%v: want error", q)
		}
	}
}
