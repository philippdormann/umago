// Package netguard builds HTTP clients for operator-configured outbound
// targets. Every connection is checked against a public-address allowlist,
// including after redirects, and dials the checked IP so DNS cannot swap the
// destination between the check and the connection.
package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ErrBlocked is returned for addresses the guard refuses.
var ErrBlocked = errors.New("address not allowed")

const maxRedirects = 4

// Allowed reports whether an IP is a public unicast address.
func Allowed(ip net.IP) bool {
	if ip == nil || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		// Carrier-grade NAT and other reserved ranges.
		if v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
			return false
		}
		if v4[0] == 0 || v4[0] >= 240 {
			return false
		}
	}
	return true
}

// ValidTarget checks the URL shape without a DNS lookup. Hostnames are
// resolved and checked on every connection by Client, so a changed DNS record
// cannot turn a saved public target into an internal one.
func ValidTarget(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.User != nil {
		return false
	}
	if u.Port() != "" {
		p, err := net.LookupPort("tcp", u.Port())
		if err != nil || p <= 0 || p > 65535 {
			return false
		}
	}
	return true
}

// Client returns a guarded client. timeout applies to dial, TLS and response
// headers; the overall request deadline is twice that.
func Client(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: timeout}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			if ip := net.ParseIP(host); ip != nil {
				if !Allowed(ip) {
					return nil, fmt.Errorf("%w: %s", ErrBlocked, ip)
				}
				return dialer.DialContext(ctx, network, addr)
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, err
			}
			if len(ips) == 0 {
				return nil, fmt.Errorf("%w: %s has no addresses", ErrBlocked, host)
			}
			for _, candidate := range ips {
				if !Allowed(candidate.IP) {
					return nil, fmt.Errorf("%w: %s resolves to %s", ErrBlocked, host, candidate.IP)
				}
			}
			// Dial the checked address, not the name, so DNS cannot swap it.
			return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].IP.String(), port))
		},
		TLSHandshakeTimeout:   timeout,
		ResponseHeaderTimeout: timeout,
		DisableKeepAlives:     true,
	}
	return &http.Client{
		Transport: transport,
		Timeout:   timeout * 2,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return errors.New("too many redirects")
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return ErrBlocked
			}
			return nil
		},
	}
}
