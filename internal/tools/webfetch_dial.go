package tools

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Connect-time half of the web_fetch SSRF guard. parseWebURL only sees the
// host as written in the URL, so a public-looking DNS name that resolves to
// 127.0.0.1, 169.254.169.254 or an RFC 1918 address (including a rebinding
// name that changes answer between check and use) passes it. The dialer below
// checks the address the socket is about to connect to, after resolution, for
// every attempt and every redirect hop.

// cgnatNet is 100.64.0.0/10 (RFC 6598 shared address space): not routable on
// the internet, used by carrier NAT, overlay networks and some cloud metadata
// services.
var cgnatNet = &net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}

// checkWebDialAddr refuses a connection whose resolved address is loopback,
// private (RFC 1918, fc00::/7), link-local, shared (100.64/10), multicast or
// unspecified. address is the "ip:port" a net.Dialer hands to Control.
// allowLoopback is the same host-controlled carve-out parseWebURL takes and
// excuses loopback only.
//
// 100.64/10 is refused at connect time only: it is where the metadata service
// of some clouds and the internal hosts of overlay networks live.
func checkWebDialAddr(address string, allowLoopback bool) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("web_fetch recusado: endereço de conexão inválido %q", address)
	}
	if i := strings.IndexByte(host, '%'); i >= 0 {
		host = host[:i] // IPv6 zone, as in fe80::1%eth0
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return fmt.Errorf("web_fetch recusado: endereço de conexão inválido %q", address)
	}
	switch {
	case ip.IsLoopback():
		if allowLoopback {
			return nil
		}
		return &webDialBlockedError{fmt.Sprintf("web_fetch recusado: o host resolve para loopback (%s)", ip)}
	case ip.IsUnspecified(), ip.IsPrivate(), ip.IsLinkLocalUnicast(), ip.IsMulticast(), cgnatNet.Contains(ip):
		return &webDialBlockedError{fmt.Sprintf("web_fetch recusado: o host resolve para rede interna/link-local (%s)", ip)}
	}
	return nil
}

// webDialBlockedError is a refusal of the dial guard. It is a type so webFetch
// can report the reason, which redactWebErr would cut with the URL.
type webDialBlockedError struct{ reason string }

func (e *webDialBlockedError) Error() string { return e.reason }

// webFetchDialer dials for the default web_fetch client. Connections to the
// target go through the guarded dialer; connections to a proxy configured in
// the environment do not, because a proxy normally lives on loopback or a
// private address. Behind a proxy the name is resolved by the proxy, so only
// parseWebURL applies to the target; egress filtering is then the proxy's job.
type webFetchDialer struct {
	guarded *net.Dialer
	plain   *net.Dialer
	fromEnv func(*http.Request) (*url.URL, error)

	mu      sync.RWMutex
	proxies map[string]struct{} // "host:port" of the proxies in use
}

func newWebFetchDialer(allowLoopback bool) *webFetchDialer {
	return &webFetchDialer{
		guarded: &net.Dialer{
			Timeout:   webFetchTimeout,
			KeepAlive: 30 * time.Second,
			Control: func(_, address string, _ syscall.RawConn) error {
				return checkWebDialAddr(address, allowLoopback)
			},
		},
		plain:   &net.Dialer{Timeout: webFetchTimeout, KeepAlive: 30 * time.Second},
		fromEnv: http.ProxyFromEnvironment,
		proxies: map[string]struct{}{},
	}
}

// proxy is the transport's Proxy func: the environment decides, and the proxy
// address is remembered so DialContext recognises it.
func (w *webFetchDialer) proxy(req *http.Request) (*url.URL, error) {
	u, err := w.fromEnv(req)
	if err == nil && u != nil {
		addr := proxyDialAddr(u)
		w.mu.Lock()
		w.proxies[addr] = struct{}{}
		w.mu.Unlock()
	}
	return u, err
}

func (w *webFetchDialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	w.mu.RLock()
	_, isProxy := w.proxies[strings.ToLower(addr)]
	w.mu.RUnlock()
	if isProxy {
		return w.plain.DialContext(ctx, network, addr)
	}
	return w.guarded.DialContext(ctx, network, addr)
}

// proxyDialAddr is the "host:port" net/http dials for proxy u.
func proxyDialAddr(u *url.URL) string {
	port := u.Port()
	if port == "" {
		switch strings.ToLower(u.Scheme) {
		case "https":
			port = "443"
		case "socks5", "socks5h":
			port = "1080"
		default:
			port = "80"
		}
	}
	return strings.ToLower(net.JoinHostPort(u.Hostname(), port))
}

// newWebFetchTransport builds the transport of the default web_fetch client.
func newWebFetchTransport(dialer *webFetchDialer) *http.Transport {
	var tr *http.Transport
	if def, ok := http.DefaultTransport.(*http.Transport); ok {
		tr = def.Clone()
	} else {
		tr = &http.Transport{
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          100,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: time.Second,
		}
	}
	tr.Proxy = dialer.proxy
	tr.DialContext = dialer.DialContext
	// A dial hook set by whoever replaced http.DefaultTransport would bypass
	// the guard for TLS connections.
	tr.DialTLSContext = nil
	return tr
}

// The default transports are shared across calls so connections are pooled
// (one per carve-out setting) instead of leaking a transport per fetch.
var (
	webFetchTransportOnce         sync.Once
	webFetchTransportStrict       *http.Transport
	webFetchTransportLoopbackOnce sync.Once
	webFetchTransportLoopback     *http.Transport
)

func webFetchTransport(allowLoopback bool) *http.Transport {
	if allowLoopback {
		webFetchTransportLoopbackOnce.Do(func() { webFetchTransportLoopback = newWebFetchTransport(newWebFetchDialer(true)) })
		return webFetchTransportLoopback
	}
	webFetchTransportOnce.Do(func() { webFetchTransportStrict = newWebFetchTransport(newWebFetchDialer(false)) })
	return webFetchTransportStrict
}
