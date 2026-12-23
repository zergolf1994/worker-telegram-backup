package dashboard

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

var errBlockedAddress = errors.New("remote URL must use a public HTTP(S) address")

// Additional special-use ranges which netip considers global unicast.
var excludedNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("168.63.129.16/32"), netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001::/23"), netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("3fff::/20"),
}

func publicAddress(host string) bool {
	ip, err := netip.ParseAddr(host)
	if err != nil || ip.Zone() != "" {
		return false
	}
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	if ip.Is6() && ip.As16()[0]&0xe0 != 0x20 {
		return false
	} // Only 2000::/3.
	for _, block := range excludedNetworks {
		if block.Contains(ip) {
			return false
		}
	}
	return true
}

func validateHTTPURL(u *url.URL) error {
	if u == nil || u.User != nil || u.Opaque != "" || (u.Scheme != "http" && u.Scheme != "https") {
		return errBlockedAddress
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" || strings.Contains(host, "%") || strings.HasSuffix(u.Host, ":") {
		return errBlockedAddress
	}
	if p := u.Port(); p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil || n == 0 {
			return errBlockedAddress
		}
	}
	return nil
}

func validateRemoteURL(u *url.URL) error {
	if err := validateHTTPURL(u); err != nil {
		return err
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") {
		return errBlockedAddress
	}
	if _, err := netip.ParseAddr(host); err == nil && !publicAddress(host) {
		return errBlockedAddress
	}
	return nil
}

// ControlContext receives the actual numeric socket address after DNS resolution.
// Checking every connection avoids a second lookup between validation and dial.
func checkSocket(_ context.Context, _, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil || !publicAddress(host) {
		return errBlockedAddress
	}
	return nil
}

type sourceConn struct{ net.Conn }

func (c sourceConn) Read(p []byte) (int, error) {
	// The receiver may be waiting for Telegram between reads. Bound only idle reads.
	if err := c.SetReadDeadline(time.Now().Add(90 * time.Second)); err != nil {
		return 0, err
	}
	return c.Conn.Read(p)
}

func newRemoteClient() *http.Client {
	dialer := net.Dialer{Timeout: 15 * time.Second, ControlContext: checkSocket}
	return &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
				conn, err := dialer.DialContext(ctx, network, address)
				if err != nil {
					return nil, err
				}
				return sourceConn{conn}, nil
			},
			Proxy: nil, DisableCompression: true, DisableKeepAlives: true,
			TLSHandshakeTimeout: 15 * time.Second, ResponseHeaderTimeout: 30 * time.Second, MaxResponseHeaderBytes: 64 << 10,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > 5 {
				return errors.New("too many redirects")
			}
			if via[len(via)-1].URL.Scheme == "https" && req.URL.Scheme != "https" {
				return errBlockedAddress
			}
			req.Header.Del("Referer")
			return validateRemoteURL(req.URL)
		},
	}
}

func remoteFilename(paths ...string) string {
	for _, s := range paths {
		if s == "" || strings.HasSuffix(s, "/") {
			continue
		}
		name := strings.TrimSpace(path.Base(strings.ReplaceAll(s, "\\", "/")))
		if name == "" || name == "." || name == ".." || len(name) > 240 || !utf8.ValidString(name) || strings.ContainsAny(name, ":") || strings.IndexFunc(name, unicode.IsControl) >= 0 {
			continue
		}
		return name
	}
	return "download.bin"
}
