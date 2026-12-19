package substrate

import (
	"errors"
	"fmt"
	"slices"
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
// provider needs a base URL. Of these only anthropic gets its key in x-api-key.
// With a base URL pergent uses the OpenAI-compatible client for every provider,
// anthropic too, and that one sends Authorization: Bearer. A review and a scan
// use the same client. The gateway replaces only a header that the request has,
// so a wrong one here fails every model call.
var modelHosts = map[string]string{
	"anthropic": "api.anthropic.com",
	"openai":    "api.openai.com",
}

// defaultClusterDomain is the DNS domain of a cluster that sets no other.
const defaultClusterDomain = "cluster.local"

// ClusterDomain is the DNS domain of the cluster, read from the text of a pod's
// /etc/resolv.conf: the rest of the search entry that starts with "svc.". With
// no such entry it is cluster.local.
func ClusterDomain(resolvConf string) string {
	domain := defaultClusterDomain
	for _, line := range strings.Split(resolvConf, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || f[0] != "search" {
			continue
		}
		domain = defaultClusterDomain // the last search line counts
		for _, entry := range f[1:] {
			name, ok := strings.CutPrefix(strings.TrimSuffix(strings.ToLower(entry), "."), "svc.")
			if ok && endpointpkg.IsDNSName(name) {
				domain = name
				break
			}
		}
	}
	return domain
}

// EgressInput is what the egress policy of one run is built from. Empty
// GitURLs (a security scan) gives no git rule. RunsModel false (a judge with
// no model) gives no model rule. NoModelKey (a model entry that needs no key)
// gives the model host a rule with no credential: it is allowed, and the
// gateway adds nothing to its requests.
type EgressInput struct {
	CallbackURL string
	// ClusterDomain is the DNS domain of the cluster (ClusterDomain). Empty
	// means cluster.local.
	ClusterDomain string
	// Namespace and SecretName name the run's credential Secret, in the Jobs
	// namespace.
	Namespace, SecretName string
	Provider, BaseURL     string
	RunsModel, NoModelKey bool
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

// ruleSlot is one rule under construction. Substrate takes one rule for a host
// and a port, whatever the scheme, and one replacement per header name in it, so
// credentials for the same host and port share a ruleSlot. hosts are the names
// of ep's host that the rule lists. bare is the role, if any, that needs the
// host with no credential (a model that needs no key).
type ruleSlot struct {
	ep      endpoint
	hosts   []string
	roles   []string
	headers []*ateapi.CredentialHeader
	bare    string
}

// isGit reports whether h is the git credential, which WithoutGit takes out.
func isGit(h *ateapi.CredentialHeader) bool {
	return strings.HasSuffix(h.GetCredentialUri(), "/"+KeyGitBasic)
}

type policyBuilder struct {
	domain string // the cluster domain
	slots  []*ruleSlot
}

// short is the name that stands for host when 2 hosts are compared: the full
// name of a Service without the cluster domain, so x.svc and x.svc.<domain> are
// one host. Any other name stays.
func (b *policyBuilder) short(host string) string {
	if name, ok := strings.CutSuffix(host, "."+b.domain); ok && strings.HasSuffix(name, ".svc") {
		return name
	}
	return host
}

// names are the names that a rule for host lists. Substrate resolves no other
// name for the actor. A name that ends in .svc has no address itself: the search
// path of the actor makes it the full name of the Service, so that one is listed
// too. The request still names the host of its URL.
func (b *policyBuilder) names(host string) []string {
	if strings.HasSuffix(host, ".svc") {
		return []string{host, host + "." + b.domain}
	}
	return []string{host}
}

// add puts role's host into the rules with credential h. A nil h allows the
// host with no credential.
func (b *policyBuilder) add(role string, ep endpoint, h *ateapi.CredentialHeader) error {
	for _, s := range b.slots {
		if b.short(s.ep.Host) != b.short(ep.Host) || s.ep.Port != ep.Port {
			continue
		}
		if s.ep.Scheme != ep.Scheme {
			return fmt.Errorf("the %s and the %s use the same host and port with different schemes; Substrate allows one rule for a host and port", s.roles[0], role)
		}
		// A role with no credential shares a rule with no other: the gateway
		// would add that credential to its requests too, and WithoutGit
		// would drop the rule with the git one.
		if (h == nil && len(s.headers) > 0) || (h != nil && s.bare != "") {
			bare, other := role, s.roles[0]
			if h != nil {
				bare, other = s.bare, role
			}
			return fmt.Errorf("the %s needs no key but uses the same host and port as the %s; Substrate allows one rule for a host and port, so the %s credential would go to it too", bare, other, other)
		}
		if h == nil {
			s.roles = append(s.roles, role)
			s.bare = role
			s.addHosts(b.names(ep.Host))
			return nil
		}
		for _, have := range s.headers {
			if have.CredentialUri == h.CredentialUri && strings.EqualFold(have.Header, h.Header) {
				s.addHosts(b.names(ep.Host))
				return nil // the same credential for the same host, e.g. 2 repos on one git host
			}
			if strings.EqualFold(have.Header, h.Header) {
				return fmt.Errorf("the %s and the %s need the %s header on the same host and port; Substrate allows one rule for a host and port, so they cannot both be set", s.roles[0], role, h.Header)
			}
		}
		s.roles = append(s.roles, role)
		s.headers = append(s.headers, h)
		s.addHosts(b.names(ep.Host))
		return nil
	}
	slot := &ruleSlot{ep: ep, hosts: b.names(ep.Host), roles: []string{role}}
	if h == nil {
		slot.bare = role
	} else {
		slot.headers = []*ateapi.CredentialHeader{h}
	}
	b.slots = append(b.slots, slot)
	return nil
}

// addHosts adds the names that the rule does not list yet: Substrate refuses one
// that is there twice.
func (s *ruleSlot) addHosts(names []string) {
	for _, n := range names {
		if !slices.Contains(s.hosts, n) {
			s.hosts = append(s.hosts, n)
		}
	}
}

func (b *policyBuilder) rules() []*ateapi.EgressRule {
	out := make([]*ateapi.EgressRule, 0, len(b.slots))
	for _, s := range b.slots {
		ports := &ateapi.Ports{Numbers: []int32{s.ep.Port}}
		// Substrate refuses effects with no header, so a rule with no
		// credential has none.
		var effects *ateapi.HttpRuleEffects
		if len(s.headers) > 0 {
			effects = &ateapi.HttpRuleEffects{ReplaceHeaders: s.headers}
		}
		if s.ep.Scheme == "http" {
			out = append(out, &ateapi.EgressRule{Http: &ateapi.HttpRule{Hostnames: s.hosts, Ports: ports, Effects: effects}})
		} else {
			out = append(out, &ateapi.EgressRule{Https: &ateapi.HttpsRule{Hostnames: s.hosts, Ports: ports, Effects: effects}})
		}
	}
	return out
}

// EgressRules builds the rules of one run's egress policy. Each rule matches
// one exact host, scheme and port; a Service of the cluster has 2 names. The
// actor holds placeholders; the gateway swaps in the real value from the run's
// Secret for these hosts only. A model that needs no key gets its host and no
// credential: the gateway sends its requests on as the actor made them.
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
	b := policyBuilder{domain: in.ClusterDomain}
	if b.domain == "" {
		b.domain = defaultClusterDomain
	}

	cb, err := parseEndpoint("callback URL", in.CallbackURL)
	if err != nil {
		return nil, err
	}
	if err := b.add("callback", cb, &ateapi.CredentialHeader{Header: "Authorization", Prefix: "Bearer ", CredentialUri: uri(keyResultToken)}); err != nil {
		return nil, err
	}

	if in.RunsModel {
		provider := strings.ToLower(strings.TrimSpace(in.Provider))
		var ep endpoint
		hasBaseURL := strings.TrimSpace(in.BaseURL) != ""
		if hasBaseURL {
			if ep, err = parseEndpoint("model base URL", in.BaseURL); err != nil {
				return nil, err
			}
		} else if host, ok := modelHosts[provider]; ok && !in.NoModelKey {
			ep = endpoint{Scheme: "https", Host: host, Port: 443}
		} else {
			return nil, errors.New("this model has no base URL; set one to run it on Substrate")
		}
		h := &ateapi.CredentialHeader{Header: "Authorization", Prefix: "Bearer ", CredentialUri: uri(keyModel)}
		switch {
		case in.NoModelKey:
			h = nil
		case provider == "anthropic" && !hasBaseURL:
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

// WithoutGit returns the rules with every git credential taken out: each header
// that reads the git key of the credential Secret. A launch gives every git rule
// that key. The input is not changed. A rule left with no credential is dropped,
// so the host is no longer allowed. A rule that also holds another credential
// (the model on the same host and port) stays with that one. A rule that had
// no credential (a model that needs no key) stays as it is.
func WithoutGit(rules []*ateapi.EgressRule) []*ateapi.EgressRule {
	// strip returns false when the rule has no credential left.
	strip := func(eff *ateapi.HttpRuleEffects) bool {
		if eff == nil {
			return true
		}
		kept := eff.ReplaceHeaders[:0:0]
		for _, h := range eff.ReplaceHeaders {
			if !isGit(h) {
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
			if !strip(c.Http.GetEffects()) {
				continue
			}
		case c.GetHttps() != nil:
			if !strip(c.Https.GetEffects()) {
				continue
			}
		}
		out = append(out, c)
	}
	return out
}
