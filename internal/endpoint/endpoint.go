// Package endpoint holds the one rule for the host of a URL that a Substrate
// rule names. The Substrate settings and the egress policy of a run both use
// it, so a URL that the settings take is one that a launch takes too.
package endpoint

import (
	"errors"
	"net/url"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"
)

// Endpoint is one exact host with its scheme and port. Host is lower case
// with no trailing dot. Port is the one in the URL, else 80 for http and 443
// for https.
type Endpoint struct {
	Scheme string
	Host   string
	Port   int32
}

// The reasons Parse gives. Each reads after a label, such as "callback URL".
// None repeats the URL, so user info in it cannot reach a log.
var (
	ErrEmpty    = errors.New("is empty")
	ErrNotURL   = errors.New("is not a valid URL")
	ErrUserInfo = errors.New("has user info; remove it")
	ErrScheme   = errors.New("must use http or https")
	ErrNoHost   = errors.New("has no host")
	ErrHost     = errors.New("host must be a DNS name, not an IP address or a pattern")
	ErrPort     = errors.New("has a port outside 1 to 65535")
	ErrExtra    = errors.New("must not have a query or a fragment")
)

// Parse reads raw into an exact host. A host must be a DNS name: an IP
// address, a wildcard or a name with a bad character is not a valid exact
// name in a rule. The port must be from 1 to 65535. User info, a query and a
// fragment are refused.
func Parse(raw string) (Endpoint, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return Endpoint{}, ErrEmpty
	}
	u, err := url.Parse(raw)
	if err != nil {
		return Endpoint{}, ErrNotURL
	}
	if u.User != nil {
		return Endpoint{}, ErrUserInfo
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return Endpoint{}, ErrScheme
	}
	// One trailing dot is the same name; Substrate refuses it in a rule.
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" {
		return Endpoint{}, ErrNoHost
	}
	last := host[strings.LastIndexByte(host, '.')+1:]
	if len(validation.IsDNS1123Subdomain(host)) != 0 || strings.Trim(last, "0123456789") == "" {
		return Endpoint{}, ErrHost
	}
	port := int32(80)
	if scheme == "https" {
		port = 443
	}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return Endpoint{}, ErrPort
		}
		port = int32(n)
	} else if strings.HasSuffix(u.Host, ":") {
		return Endpoint{}, ErrPort // "host:" with an empty port
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#") {
		return Endpoint{}, ErrExtra
	}
	return Endpoint{Scheme: scheme, Host: host, Port: int32(port)}, nil
}
