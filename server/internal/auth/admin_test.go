package auth

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSessionCookieSecure(t *testing.T) {
	cases := []struct {
		name   string
		secure bool
		set    bool
		proto  string
		tls    bool
		want   bool
	}{
		{name: "auto plain http", want: false},
		{name: "auto forwarded https", proto: "https", want: true},
		{name: "auto forwarded https mixed case", proto: "HTTPS", want: true},
		{name: "auto forwarded http over tls", proto: "http", tls: true, want: true},
		{name: "auto tls", tls: true, want: true},
		{name: "forced secure over http", secure: true, set: true, want: true},
		{name: "forced insecure over https", secure: false, set: true, proto: "https", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := NewAdmin("", "", nil)
			a.SetSecureCookies(tc.secure, tc.set)
			r := httptest.NewRequest(http.MethodGet, "/admin", nil)
			if tc.proto != "" {
				r.Header.Set("X-Forwarded-Proto", tc.proto)
			}
			if tc.tls {
				r.TLS = &tls.ConnectionState{}
			}
			calls := []struct {
				name string
				call func(w http.ResponseWriter)
			}{
				{"set", func(w http.ResponseWriter) { a.SetCookie(w, r, "tok") }},
				{"clear", func(w http.ResponseWriter) { a.ClearCookie(w, r) }},
			}
			for _, c := range calls {
				w := httptest.NewRecorder()
				c.call(w)
				cookies := w.Result().Cookies()
				if len(cookies) != 1 {
					t.Fatalf("%s: got %d cookies, want 1", c.name, len(cookies))
				}
				if got := cookies[0].Secure; got != tc.want {
					t.Errorf("%s: Secure = %v, want %v", c.name, got, tc.want)
				}
			}
		})
	}
}
