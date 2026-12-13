package substrate

import (
	"errors"
	"fmt"
	"strings"

	"google.golang.org/protobuf/proto"
	"k8s.io/apimachinery/pkg/util/validation"

	endpointpkg "github.com/gopaytech/pergent.sh/internal/endpoint"
	"github.com/gopaytech/pergent.sh/internal/substrate/ateapi"
)

// Credential keys in the run's credential Secret. The git key is KeyGitBasic.
const (
	keyResultToken = "result-token"
	keyModel       = "llm-api-key"
)

// modelHosts is the host of a provider that has no base URL. Any other
// provider needs a base URL.
var modelHosts = map[string]string{
	"anthropic": "api.anthropic.com",
	"openai":    "api.openai.com",
}

// EgressInput is what the egress policy of one run is built from. Empty
// GitURLs (a security scan) gives no git rule. HasModelKey false (a judge with
// no model) gives no model rule.
type EgressInput struct {
	CallbackURL string
	// Namespace and SecretName name the run's credential Secret, in the Jobs
	// namespace.
	Namespace, SecretName string
	Provider, BaseURL     string
	HasModelKey           bool
	GitURLs               []string
}

// endpoint is one exact host, with its scheme and port.
type endpoint = endpointpkg.Endpoint

// parseEndpoint reads a URL into an exact host, by the rule the settings use
// (package endpoint). It never repeats the URL in an error, so user info in it
// cannot reach a log. label names the URL.
func parseEndpoint(label, raw string) (endpoint, error) {
	parse := endpointpkg.Parse
	if label == "callback URL" {
		parse = endpointpkg.ParseCallback // the settings refuse a query and a fragment here too
	}
	ep, err := parse(raw)
	if err != nil {
		return endpoint{}, fmt.Errorf("%s %w", label, err)
	}
	return ep, nil
}

// ruleSlot is one rule under construction. Substrate takes one rule for a host and
// a port, whatever the scheme, and one replacement per header name in it, so
// credentials for the same host and port share a ruleSlot.
type ruleSlot struct {
	ep      endpoint
	roles   []string
	headers []*ateapi.CredentialHeader
}

type policyBuilder struct {
	slots []*ruleSlot
}

func (b *policyBuilder) add(role string, ep endpoint, h *ateapi.CredentialHeader) error {
	for _, s := range b.slots {
		if s.ep.Host != ep.Host || s.ep.Port != ep.Port {
			continue
		}
		if s.ep.Scheme != ep.Scheme {
			return fmt.Errorf("the %s and the %s use the same host and port with different schemes; Substrate allows one rule for a host and port", s.roles[0], role)
		}
		for _, have := range s.headers {
			if have.CredentialUri == h.CredentialUri && strings.EqualFold(have.Header, h.Header) {
				return nil // the same credential for the same host, e.g. 2 repos on one git host
			}
			if strings.EqualFold(have.Header, h.Header) {
				return fmt.Errorf("the %s and the %s need the %s header on the same host and port; Substrate allows one rule for a host and port, so they cannot both be set", s.roles[0], role, h.Header)
			}
		}
		s.roles = append(s.roles, role)
		s.headers = append(s.headers, h)
		return nil
	}
	b.slots = append(b.slots, &ruleSlot{ep: ep, roles: []string{role}, headers: []*ateapi.CredentialHeader{h}})
	return nil
}

func (b *policyBuilder) rules() []*ateapi.EgressRule {
	out := make([]*ateapi.EgressRule, 0, len(b.slots))
	for _, s := range b.slots {
		hosts := []string{s.ep.Host}
		ports := &ateapi.Ports{Numbers: []int32{s.ep.Port}}
		effects := &ateapi.HttpRuleEffects{ReplaceHeaders: s.headers}
		if s.ep.Scheme == "http" {
			out = append(out, &ateapi.EgressRule{Http: &ateapi.HttpRule{Hostnames: hosts, Ports: ports, Effects: effects}})
		} else {
			out = append(out, &ateapi.EgressRule{Https: &ateapi.HttpsRule{Hostnames: hosts, Ports: ports, Effects: effects}})
		}
	}
	return out
}

// EgressRules builds the rules of one run's egress policy. Each rule matches
// one exact host, scheme and port. The actor holds placeholders; the gateway
// swaps in the real value from the run's Secret for these hosts only.
//
// Order: callback, model, then git hosts in the order given. An error means
// the run cannot be launched on Substrate, and no rules are returned.
func EgressRules(in EgressInput) ([]*ateapi.EgressRule, error) {
	if len(validation.IsDNS1123Label(in.Namespace)) != 0 {
		return nil, errors.New("the Jobs namespace is not a valid namespace name")
	}
	if len(validation.IsDNS1123Subdomain(in.SecretName)) != 0 {
		return nil, errors.New("the secret name is not a valid name")
	}
	uri := func(key string) string {
		return fmt.Sprintf("ate-secret://k8s.io/default/%s/%s/%s", in.Namespace, in.SecretName, key)
	}
	var b policyBuilder

	cb, err := parseEndpoint("callback URL", in.CallbackURL)
	if err != nil {
		return nil, err
	}
	if err := b.add("callback", cb, &ateapi.CredentialHeader{Header: "Authorization", Prefix: "Bearer ", CredentialUri: uri(keyResultToken)}); err != nil {
		return nil, err
	}

	if in.HasModelKey {
		provider := strings.ToLower(strings.TrimSpace(in.Provider))
		var ep endpoint
		if strings.TrimSpace(in.BaseURL) != "" {
			if ep, err = parseEndpoint("model base URL", in.BaseURL); err != nil {
				return nil, err
			}
		} else if host, ok := modelHosts[provider]; ok {
			ep = endpoint{Scheme: "https", Host: host, Port: 443}
		} else {
			return nil, errors.New("this model has no base URL; set one to run it on Substrate")
		}
		h := &ateapi.CredentialHeader{Header: "Authorization", Prefix: "Bearer ", CredentialUri: uri(keyModel)}
		if provider == "anthropic" {
			h = &ateapi.CredentialHeader{Header: "x-api-key", CredentialUri: uri(keyModel)}
		}
		if err := b.add("model", ep, h); err != nil {
			return nil, err
		}
	}

	for i, raw := range in.GitURLs {
		ep, err := parseEndpoint(fmt.Sprintf("git URL %d", i+1), raw)
		if err != nil {
			return nil, err
		}
		if err := b.add("git host", ep, &ateapi.CredentialHeader{Header: "Authorization", Prefix: "Basic ", CredentialUri: uri(KeyGitBasic)}); err != nil {
			return nil, err
		}
	}
	return b.rules(), nil
}

// WithoutGit returns the rules with every git credential taken out. The input
// is not changed. A rule left with no credential is dropped, so the host is no
// longer allowed; a rule that also holds another credential (the model on the
// same host and port) stays with that one.
//
// A header goes when it reads the git key of the credential Secret, anywhere,
// or when it is a Basic Authorization header on one of gitHosts. Host names
// compare in lower case.
func WithoutGit(rules []*ateapi.EgressRule, gitHosts []string) []*ateapi.EgressRule {
	hosts := make(map[string]bool, len(gitHosts))
	for _, h := range gitHosts {
		hosts[strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), ".")] = true
	}
	onGitHost := func(names []string) bool {
		for _, n := range names {
			if hosts[strings.TrimSuffix(strings.ToLower(n), ".")] {
				return true
			}
		}
		return false
	}
	// strip returns false when the rule has no credential left.
	strip := func(names []string, eff *ateapi.HttpRuleEffects) bool {
		if eff == nil {
			return true
		}
		gitHost := onGitHost(names)
		kept := eff.ReplaceHeaders[:0:0]
		for _, h := range eff.ReplaceHeaders {
			isGit := strings.HasSuffix(h.GetCredentialUri(), "/"+KeyGitBasic) ||
				(gitHost && strings.EqualFold(h.GetHeader(), "Authorization") && h.GetPrefix() == "Basic ")
			if !isGit {
				kept = append(kept, h)
			}
		}
		eff.ReplaceHeaders = kept
		return len(kept) > 0
	}
	out := make([]*ateapi.EgressRule, 0, len(rules))
	for _, r := range rules {
		c := proto.Clone(r).(*ateapi.EgressRule)
		switch {
		case c.GetHttp() != nil:
			if !strip(c.Http.GetHostnames(), c.Http.GetEffects()) {
				continue
			}
		case c.GetHttps() != nil:
			if !strip(c.Https.GetHostnames(), c.Https.GetEffects()) {
				continue
			}
		}
		out = append(out, c)
	}
	return out
}
