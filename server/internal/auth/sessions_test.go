package auth

import "testing"

func TestSessionInfoDescribe(t *testing.T) {
	cases := []struct {
		name                string
		ua                  string
		browser, os, device string
	}{
		{"chrome mac", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36", "Chrome", "macOS", "Desktop"},
		{"safari iphone", "Mozilla/5.0 (iPhone; CPU iPhone OS 17_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Mobile/15E148 Safari/604.1", "Safari", "iOS", "Mobile"},
		{"firefox linux", "Mozilla/5.0 (X11; Linux x86_64; rv:127.0) Gecko/20100101 Firefox/127.0", "Firefox", "Linux", "Desktop"},
		{"no agent", "", "", "", ""},
		{"curl", "curl/8.4.0", "", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			si := SessionInfo{UserAgent: tc.ua}
			si.describe()
			if si.Browser != tc.browser || si.OS != tc.os || si.Device != tc.device {
				t.Errorf("describe(%q) = %s/%s/%s, want %s/%s/%s", tc.ua, si.Browser, si.OS, si.Device, tc.browser, tc.os, tc.device)
			}
		})
	}
}
