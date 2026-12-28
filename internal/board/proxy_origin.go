package board

import (
	"errors"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// SignoffProxyReason refuses signed answers on the proxy origin: the passkey
// is bound to the localhost origin.
const SignoffProxyReason = "signed answers need the page opened on localhost on the board's machine"

var proxyHostname = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)

// ParseProxyOrigin validates the one extra origin that a local HTTPS reverse
// proxy serves the board on, and returns it as a browser sends it: lowercase,
// without the default port. An empty value is no proxy.
func ParseProxyOrigin(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	refused := errors.New("expected one https://host[:port] origin with a full domain name, without a path")
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.User != nil || !strings.EqualFold(raw, "https://"+parsed.Host) {
		return "", refused
	}
	host, port := strings.ToLower(parsed.Hostname()), parsed.Port()
	if !proxyHostname.MatchString(host) || net.ParseIP(host) != nil || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(parsed.Host, ":") {
		return "", refused
	}
	if port == "" {
		return "https://" + host, nil
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "", refused
	}
	if n == 443 {
		return "https://" + host, nil
	}
	return "https://" + net.JoinHostPort(host, strconv.Itoa(n)), nil
}

// proxied reports whether a request arrived on the configured proxy origin.
func (l *Live) proxied(host string) bool {
	return l.ProxyOrigin != "" && "https://"+host == l.ProxyOrigin
}
