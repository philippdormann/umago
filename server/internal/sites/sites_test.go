package sites

import (
	"errors"
	"testing"
)

func TestNormaliseDomain(t *testing.T) {
	for _, c := range []struct {
		raw     string
		want    string
		invalid bool
	}{
		{"Example.COM", "example.com", false},
		{"https://www.Example.com/path", "example.com", false},
		{"localhost:8080", "localhost:8080", false},
		{"intranet", "intranet", false},
		{"intranet.local:8080", "intranet.local:8080", false},
		{"", "", true},
		{"127.0.0.1", "", true},
		{"127.0.0.1:8080", "", true},
		{"-intranet", "", true},
		{"intranet-", "", true},
		{"bad..com", "", true},
	} {
		got, err := NormaliseDomain(c.raw)
		if c.invalid {
			if !errors.Is(err, ErrInvalid) {
				t.Errorf("%q: want invalid domain, got %q, %v", c.raw, got, err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%q: got %q, %v; want %q", c.raw, got, err, c.want)
		}
	}
}
