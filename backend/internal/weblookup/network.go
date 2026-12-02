package weblookup

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

var errUnsafeTarget = errors.New("web address must resolve to a public HTTP or HTTPS endpoint")

var nonPublicNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
}
var publicIPv6Network = netip.MustParsePrefix("2000::/3")

func publicAddress(address netip.Addr) bool {
	address = address.Unmap()
	if !address.IsGlobalUnicast() || address.IsPrivate() || address.Zone() != "" ||
		(address.Is6() && !publicIPv6Network.Contains(address)) {
		return false
	}
	for _, prefix := range nonPublicNetworks {
		if prefix.Contains(address) {
			return false
		}
	}
	return true
}

func validTarget(target *url.URL) bool {
	if target == nil || target.User != nil || target.Opaque != "" || len(target.String()) > 2048 {
		return false
	}
	port := target.Port()
	if !((target.Scheme == "http" && (port == "" || port == "80")) ||
		(target.Scheme == "https" && (port == "" || port == "443"))) {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(target.Hostname()), ".")
	if ip, err := netip.ParseAddr(host); err == nil {
		return publicAddress(ip)
	}
	return strings.Contains(host, ".") && !strings.HasSuffix(host, ".localhost") &&
		!strings.HasSuffix(host, ".local") && !strings.HasSuffix(host, ".internal")
}

func checkRedirect(request *http.Request, hops []*http.Request) error {
	if len(hops) > 2 || !validTarget(request.URL) {
		return errUnsafeTarget
	}
	return nil
}

func publicTransport() *http.Transport {
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	return &http.Transport{
		DisableKeepAlives: true, TLSHandshakeTimeout: 2 * time.Second, MaxResponseHeaderBytes: 32 << 10,
		DialContext: func(ctx context.Context, network, endpoint string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(endpoint)
			if err != nil {
				return nil, errUnsafeTarget
			}
			addresses, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			if err != nil {
				return nil, err
			}
			for _, address := range addresses {
				if !publicAddress(address) {
					return nil, errUnsafeTarget
				}
			}
			for _, address := range addresses {
				connection, err := dialer.DialContext(ctx, network, net.JoinHostPort(address.String(), port))
				if err == nil {
					return connection, nil
				}
			}
			return nil, errUnsafeTarget
		},
	}
}
