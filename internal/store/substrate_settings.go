package store

import (
	"net"
	"net/url"
	"strings"
)

// DefaultSubstrateAddress is the Substrate API address used when the setting
// is empty: the in-cluster service of a standard install.
const DefaultSubstrateAddress = "api.ate-system.svc:443"

// SubstrateSettings is the Substrate card of Global settings. Enabled is the
// switch. WorkerLabels pick the workers a run may use and may be empty.
type SubstrateSettings struct {
	Enabled      bool
	Address      string
	Atespace     string
	CallbackURL  string
	WorkerLabels map[string]string
}

// WithDefaults fills an empty address and an empty callback URL. A value that
// is set stays as it is.
func (s SubstrateSettings) WithDefaults(callbackURL string) SubstrateSettings {
	if s.Address == "" {
		s.Address = DefaultSubstrateAddress
	}
	if s.CallbackURL == "" {
		s.CallbackURL = callbackURL
	}
	return s
}

// Check returns one reason for each field that is empty or does not parse,
// and nothing when the fields are good. It checks the fields only: the
// image, the token file and the cluster are checked elsewhere. A reason never
// repeats the value of the field, so no user info can leak.
func (s SubstrateSettings) Check() []string {
	var reasons []string
	if strings.TrimSpace(s.Atespace) == "" {
		reasons = append(reasons, "The atespace is empty. Set the atespace that pergent.sh runs in.")
	}
	if s.Address == "" {
		reasons = append(reasons, "The Substrate address is empty. Set it as host:port.")
	} else if host, port, err := net.SplitHostPort(s.Address); err != nil || host == "" || port == "" {
		reasons = append(reasons, "The Substrate address must be host:port, with no scheme.")
	}
	if s.CallbackURL == "" {
		reasons = append(reasons, "The callback URL is empty. Set the URL that runs use to reach pergent.sh.")
	} else if u, err := url.Parse(s.CallbackURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		reasons = append(reasons, "The callback URL must be an http or https URL with a host and no user info.")
	}
	return reasons
}
