package core

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
)

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func cut(s, sep string) (string, string) { x, y, _ := strings.Cut(s, sep); return x, y }

var errPrivate = errors.New("that address belongs to a private network, which this server doesn't contact")

// publicIP reports whether an address is on the open internet.
func publicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsMulticast() || ip.IsUnspecified() || ip.IsInterfaceLocalMulticast() {
		return false
	}
	for _, p := range []string{"100.64.0.0/10", "192.0.0.0/24", "198.18.0.0/15", "240.0.0.0/4", "0.0.0.0/8", "64:ff9b::/96", "fec0::/10"} {
		if netip.MustParsePrefix(p).Contains(ip) {
			return false
		}
	}
	return true
}

// CheckAddress refuses addresses inside the network of the server, which
// people could otherwise reach through it.
func (a *Service) CheckAddress(ctx context.Context, u *url.URL) error {
	if a.Cfg.Limits.WebhookPrivate {
		return nil
	}
	h := u.Hostname()
	if h == "" {
		return Bad(422, "That isn't a full address.")
	}
	if ip, err := netip.ParseAddr(h); err == nil {
		if !publicIP(ip) {
			return Bad(422, "That address belongs to a private network, which this server doesn't contact.")
		}
		return nil
	}
	if p, _ := http.ProxyFromEnvironment(&http.Request{URL: u}); p != nil {
		return nil // the proxy looks the name up and applies its own rules
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	l, err := net.DefaultResolver.LookupNetIP(ctx, "ip", h)
	if err != nil {
		return Bad(422, "There is no server called %s.", h)
	}
	for _, ip := range l {
		if !publicIP(ip) {
			return Bad(422, "That address belongs to a private network, which this server doesn't contact.")
		}
	}
	return nil
}

// Client makes requests to addresses that people entered. private lets it
// reach the server's own network.
func Client(private bool, timeout time.Duration) *http.Client {
	d := &net.Dialer{Timeout: 10 * time.Second}
	t := &http.Transport{Proxy: http.ProxyFromEnvironment, DialContext: d.DialContext, TLSHandshakeTimeout: 10 * time.Second, MaxIdleConns: 50, IdleConnTimeout: 90 * time.Second, ForceAttemptHTTP2: true}
	if !private {
		// Checked on the address that is really dialed, so a name can't point
		// somewhere else between the check and the request.
		guarded := &net.Dialer{Timeout: 10 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil || !publicIP(ap.Addr()) {
				return errPrivate
			}
			return nil
		}}
		t.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if proxied(addr) {
				return d.DialContext(ctx, network, addr)
			}
			return guarded.DialContext(ctx, network, addr)
		}
	}
	return &http.Client{Transport: t, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// proxied reports whether an address is the configured proxy itself.
func proxied(addr string) bool {
	for _, s := range []string{"http", "https"} {
		p, err := http.ProxyFromEnvironment(&http.Request{URL: &url.URL{Scheme: s, Host: "example.com"}})
		if err == nil && p != nil && (p.Host == addr || net.JoinHostPort(p.Hostname(), "80") == addr) {
			return true
		}
	}
	return false
}

// InsecureClient is Client without certificate checks, for webhooks whose
// owner turned them off.
func InsecureClient(private bool, timeout time.Duration) *http.Client {
	c := Client(private, timeout)
	c.Transport.(*http.Transport).TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	return c
}
