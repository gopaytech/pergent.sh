package substrate

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/gopaytech/pergent.sh/internal/substrate/ateapi"
)

// flatRule is one rule in a comparable form. Host has every name of the rule,
// with a comma between 2.
type flatRule struct {
	Scheme  string
	Host    string
	Port    int32
	Headers []flatHeader
}

type flatHeader struct{ Header, Prefix, URI string }

func flatten(t *testing.T, rules []*ateapi.EgressRule) []flatRule {
	t.Helper()
	var out []flatRule
	for _, r := range rules {
		var f flatRule
		var hosts []string
		var ports *ateapi.Ports
		var eff *ateapi.HttpRuleEffects
		switch {
		case r.GetHttp() != nil:
			f.Scheme, hosts, ports, eff = "http", r.GetHttp().GetHostnames(), r.GetHttp().GetPorts(), r.GetHttp().GetEffects()
		case r.GetHttps() != nil:
			f.Scheme, hosts, ports, eff = "https", r.GetHttps().GetHostnames(), r.GetHttps().GetPorts(), r.GetHttps().GetEffects()
		default:
			t.Fatalf("rule is neither http nor https: %v", r)
		}
		if len(hosts) == 0 {
			t.Fatalf("a rule must name a host: %v", r)
		}
		if len(ports.GetNumbers()) != 1 || ports.GetAll() != nil {
			t.Fatalf("a rule must name exactly one port, got %v", ports)
		}
		f.Host, f.Port = strings.Join(hosts, ","), ports.GetNumbers()[0]
		for _, h := range eff.GetReplaceHeaders() {
			f.Headers = append(f.Headers, flatHeader{h.GetHeader(), h.GetPrefix(), h.GetCredentialUri()})
		}
		out = append(out, f)
	}
	return out
}

// checkRulesLikeSubstrate repeats what Substrate v1.0.1 checks on a policy
// (cmd/ateapi/internal/apivalidation/egress_policy.go): at most 256 rules,
// valid host names, no two rules that tie on a host and port whatever their
// protocol, at least one effect, no repeated header, at most 16 headers, and
// a well-formed credential URI.
func checkRulesLikeSubstrate(t *testing.T, rules []*ateapi.EgressRule) {
	t.Helper()
	if len(rules) > 256 {
		t.Errorf("more than 256 rules")
	}
	ties := map[string]bool{}
	for _, f := range flatten(t, rules) {
		k := fmt.Sprintf("%s:%d", f.Host, f.Port)
		for _, host := range strings.Split(f.Host, ",") {
			if host != strings.ToLower(host) || strings.HasSuffix(host, ".") || strings.ContainsAny(host, "*:/@") ||
				len(validation.IsDNS1123Subdomain(host)) != 0 {
				t.Errorf("host %q is not a valid exact name", host)
			}
			// A name twice in one rule is refused too.
			tie := fmt.Sprintf("%s:%d", host, f.Port)
			if ties[tie] {
				t.Errorf("a name is there twice: %s", tie)
			}
			ties[tie] = true
		}
		if len(f.Headers) == 0 || len(f.Headers) > 16 {
			t.Errorf("rule %s needs 1 to 16 headers", k)
		}
		seen := map[string]bool{}
		for _, h := range f.Headers {
			n := strings.ToLower(h.Header)
			if seen[n] {
				t.Errorf("rule %s repeats header %s", k, n)
			}
			seen[n] = true
			u := strings.TrimPrefix(h.URI, "ate-secret://")
			if u == h.URI || len(strings.Split(u, "/")) < 3 || strings.HasSuffix(u, "/") || strings.Contains(u, "//") || strings.ContainsAny(u, "%?#@") {
				t.Errorf("credential URI %q is malformed", h.URI)
			}
		}
	}
}

func baseInput() EgressInput {
	return EgressInput{
		CallbackURL: "https://pergent.example.com",
		Namespace:   "pergent-jobs",
		SecretName:  "run-1-secrets",
		Provider:    "anthropic",
		HasModelKey: true,
		GitURLs:     []string{"https://git.example.com/team/app.git", "https://git.example.org/team/lib.git"},
	}
}

const uriBase = "ate-secret://k8s.io/default/pergent-jobs/run-1-secrets/"

func TestEgressReview(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		provider, baseURL string
		modelHost         string
		header, prefix    string
	}{
		{"anthropic", "", "api.anthropic.com", "x-api-key", ""},
		{"openai", "", "api.openai.com", "Authorization", "Bearer "},
		{"openai-compatible", "https://llm.example.com/v1", "llm.example.com", "Authorization", "Bearer "},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			t.Parallel()
			in := baseInput()
			in.Provider, in.BaseURL = tc.provider, tc.baseURL
			rules, err := EgressRules(in)
			if err != nil {
				t.Fatal(err)
			}
			want := []flatRule{
				{"https", "pergent.example.com", 443, []flatHeader{{"Authorization", "Bearer ", uriBase + "result-token"}}},
				{"https", tc.modelHost, 443, []flatHeader{{tc.header, tc.prefix, uriBase + "llm-api-key"}}},
				{"https", "git.example.com", 443, []flatHeader{{"Authorization", "Basic ", uriBase + "git-basic"}}},
				{"https", "git.example.org", 443, []flatHeader{{"Authorization", "Basic ", uriBase + "git-basic"}}},
			}
			if got := flatten(t, rules); !reflect.DeepEqual(got, want) {
				t.Errorf("rules =\n%v\nwant\n%v", got, want)
			}
			checkRulesLikeSubstrate(t, rules)
		})
	}
}

func TestEgressHTTPCallback(t *testing.T) {
	t.Parallel()
	in := baseInput()
	in.CallbackURL = "http://pergent-sh.pergent.svc:8080"
	rules, err := EgressRules(in)
	if err != nil {
		t.Fatal(err)
	}
	if rules[0].GetHttp() == nil || rules[0].GetHttps() != nil {
		t.Fatalf("callback rule must be http: %v", rules[0])
	}
	got := flatten(t, rules)[0]
	want := flatRule{"http", "pergent-sh.pergent.svc,pergent-sh.pergent.svc.cluster.local", 8080, []flatHeader{{"Authorization", "Bearer ", uriBase + "result-token"}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("callback rule = %v, want %v", got, want)
	}
	checkRulesLikeSubstrate(t, rules)
}

// The search path of an actor turns a name that ends in .svc into the full name
// of the Service, and Substrate resolves only names that a rule lists. So such a
// rule has both, whatever it is for. Any other name is alone.
func TestEgressServiceNames(t *testing.T) {
	t.Parallel()
	in := baseInput()
	in.ClusterDomain = "k8s.example.org"
	in.CallbackURL = "http://pergent-sh.pergent.svc:8080"
	in.BaseURL = "http://llm.models.svc/v1"
	in.GitURLs = []string{"https://git.tools.svc/a.git", "https://git.tools.svc/b.git", "https://svc.example.com/c.git",
		"https://full.tools.svc.k8s.example.org/d.git"}
	rules, err := EgressRules(in)
	if err != nil {
		t.Fatal(err)
	}
	checkRulesLikeSubstrate(t, rules)
	var got []string
	for _, f := range flatten(t, rules) {
		got = append(got, fmt.Sprintf("%s:%d", f.Host, f.Port))
	}
	want := []string{
		"pergent-sh.pergent.svc,pergent-sh.pergent.svc.k8s.example.org:8080",
		"llm.models.svc,llm.models.svc.k8s.example.org:80",
		"git.tools.svc,git.tools.svc.k8s.example.org:443",
		"svc.example.com:443",
		"full.tools.svc.k8s.example.org:443",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("rules =\n%v\nwant\n%v", got, want)
	}
	if after := flatten(t, WithoutGit(rules, nil)); len(after) != 2 || after[0].Host+after[1].Host !=
		"pergent-sh.pergent.svc,pergent-sh.pergent.svc.k8s.example.orgllm.models.svc,llm.models.svc.k8s.example.org" {
		t.Errorf("without git = %v; want the callback and the model with both names", after)
	}
}

// The short and the full name of a Service are one host.
func TestEgressServiceSameHost(t *testing.T) {
	t.Parallel()
	const short, full = "pergent-sh.pergent.svc", "pergent-sh.pergent.svc.cluster.local"
	for name, tc := range map[string]struct {
		callback, model, git string
		wantErr              bool
	}{
		"git on the callback":            {"https://" + short, "", "https://" + full + "/a.git", true},
		"git on the callback, full":      {"https://" + full, "", "https://" + short + "/a.git", true},
		"git on it, other scheme":        {"http://" + short + ":443", "", "https://" + full + "/a.git", true},
		"git on it, other port":          {"http://" + short + ":8080", "", "https://" + full + "/a.git", false},
		"model on the callback":          {"https://" + short, "https://" + full + "/v1", "", false}, // x-api-key, one rule
		"model on the callback, full":    {"https://" + full, "https://" + short + "/v1", "", false},
		"another domain is another host": {"https://" + short, "", "https://" + short + ".example.com/a.git", false},
	} {
		in := baseInput()
		in.CallbackURL, in.BaseURL, in.GitURLs = tc.callback, tc.model, nil
		if tc.git != "" {
			in.GitURLs = []string{tc.git}
		}
		rules, err := EgressRules(in)
		if (err != nil) != tc.wantErr {
			t.Errorf("%s: err = %v; want an error: %v", name, err, tc.wantErr)
		}
		checkRulesLikeSubstrate(t, rules)
		if tc.model != "" && (len(rules) != 1 || len(flatten(t, rules)[0].Headers) != 2 || len(rules[0].GetHttps().GetHostnames()) != 2) {
			t.Errorf("%s: rules = %v; want one, with both names and both headers", name, flatten(t, rules))
		}
	}
}

func TestClusterDomain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ conf, want string }{
		"default cluster": {"search pergent.svc.cluster.local svc.cluster.local cluster.local\nnameserver 10.96.0.10\noptions ndots:5\n", "cluster.local"},
		"own domain":      {"nameserver 10.96.0.10\nsearch pergent.svc.k8s.example.org svc.k8s.example.org k8s.example.org example.net\n", "k8s.example.org"},
		"tabs, dot, case": {"search\tpergent.svc.K8s.example.org.\tsvc.K8s.example.org.\n", "k8s.example.org"},
		"last line wins":  {"search svc.old.example\nsearch svc.new.example\n", "new.example"},
		"comment":         {"# search svc.old.example\n;search svc.old.example\n", "cluster.local"},
		"no svc entry":    {"search example.com corp.example.com\n", "cluster.local"},
		"not a name":      {"search svc.bad_name! svc.\n", "cluster.local"},
		"no search":       {"nameserver 10.96.0.10\n", "cluster.local"},
		"empty":           {"", "cluster.local"},
	} {
		if got := ClusterDomain(tc.conf); got != tc.want {
			t.Errorf("%s: ClusterDomain = %q; want %q", name, got, tc.want)
		}
	}
}

func TestEgressNoModelKey(t *testing.T) {
	t.Parallel()
	in := baseInput()
	in.HasModelKey = false
	in.Provider = "mistral" // no base URL, but no key, so no refusal
	rules, err := EgressRules(in)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range flatten(t, rules) {
		for _, h := range f.Headers {
			if strings.HasSuffix(h.URI, "/llm-api-key") {
				t.Errorf("model rule present: %v", f)
			}
		}
	}
	if len(rules) != 3 {
		t.Errorf("want callback and 2 git rules, got %d", len(rules))
	}
}

func TestEgressSecurityNoGit(t *testing.T) {
	t.Parallel()
	in := baseInput()
	in.GitURLs = nil
	rules, err := EgressRules(in)
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 2 {
		t.Errorf("want callback and model rules, got %d", len(rules))
	}
}

func TestEgressUnknownProviderNoBaseURL(t *testing.T) {
	t.Parallel()
	in := baseInput()
	in.Provider = "mistral"
	_, err := EgressRules(in)
	if err == nil || err.Error() != "this model has no base URL; set one to run it on Substrate" {
		t.Fatalf("err = %v", err)
	}
	// The same provider with a base URL is fine.
	in.BaseURL = "https://api.mistral.example.com/v1"
	rules, err := EgressRules(in)
	if err != nil {
		t.Fatal(err)
	}
	if got := flatten(t, rules)[1].Host; got != "api.mistral.example.com" {
		t.Errorf("model host = %q", got)
	}
}

// A model base URL or a git URL with a query is fine: only its host is used.
// The callback URL may not have one.
func TestEgressQueryOnlyRefusedInTheCallback(t *testing.T) {
	t.Parallel()
	in := baseInput()
	in.Provider, in.BaseURL = "mistral", "https://api.mistral.example.com/v1?api-version=2024"
	in.GitURLs = []string{"https://git.example.com/a.git?ref=x"}
	if _, err := EgressRules(in); err != nil {
		t.Errorf("base URL and git URL with a query: %v", err)
	}
	for _, cb := range []string{"https://pergent.example.com/?a=1", "https://pergent.example.com/#top"} {
		in := baseInput()
		in.CallbackURL = cb
		if _, err := EgressRules(in); err == nil || !strings.Contains(err.Error(), "callback URL must not have a query or a fragment") {
			t.Errorf("callback %q: err = %v", cb, err)
		}
	}
}

func TestEgressExactHostsOnly(t *testing.T) {
	t.Parallel()
	in := baseInput()
	in.CallbackURL = "https://PERGENT.Example.COM:8443/base"
	in.GitURLs = []string{"https://Git.Example.com./a.git", "https://git.example.com/b.git", "https://git.example.com:8443/c.git"}
	rules, err := EgressRules(in)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range flatten(t, rules) {
		got = append(got, fmt.Sprintf("%s://%s:%d", f.Scheme, f.Host, f.Port))
	}
	want := []string{
		"https://pergent.example.com:8443", "https://api.anthropic.com:443",
		"https://git.example.com:443", "https://git.example.com:8443",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("rules = %v, want %v", got, want)
	}
	checkRulesLikeSubstrate(t, rules)
}

func TestEgressBadURLs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		set   func(*EgressInput)
		leak  string
		wants string
	}{
		{"callback user info", func(in *EgressInput) { in.CallbackURL = "https://bob:s3cr3t@pergent.example.com" }, "s3cr3t", "callback URL"},
		{"callback user only", func(in *EgressInput) { in.CallbackURL = "https://tokenvalue@pergent.example.com" }, "tokenvalue", "callback URL"},
		{"git user info", func(in *EgressInput) { in.GitURLs = []string{"https://oauth2:glpat-abc@git.example.com/a.git"} }, "glpat-abc", "git URL"},
		{"callback no host", func(in *EgressInput) { in.CallbackURL = "https:///path" }, "", "callback URL"},
		{"callback empty", func(in *EgressInput) { in.CallbackURL = "" }, "", "callback URL"},
		{"callback ftp", func(in *EgressInput) { in.CallbackURL = "ftp://pergent.example.com" }, "", "callback URL"},
		{"git ssh scheme", func(in *EgressInput) { in.GitURLs = []string{"ssh://git@git.example.com/a.git"} }, "", "git URL"},
		{"git scp form", func(in *EgressInput) { in.GitURLs = []string{"git@git.example.com:team/a.git"} }, "git@git", "git URL"},
		{"callback ip", func(in *EgressInput) { in.CallbackURL = "https://10.0.0.5" }, "", "callback URL"},
		{"callback ipv6", func(in *EgressInput) { in.CallbackURL = "https://[::1]:8080" }, "", "callback URL"},
		{"callback bad port", func(in *EgressInput) { in.CallbackURL = "https://pergent.example.com:99999" }, "", "callback URL"},
		{"callback wildcard", func(in *EgressInput) { in.CallbackURL = "https://*.example.com" }, "", "callback URL"},
		{"base URL user info", func(in *EgressInput) { in.BaseURL = "https://u:pw0rd@llm.example.com/v1" }, "pw0rd", "base URL"},
		{"no namespace", func(in *EgressInput) { in.Namespace = "" }, "", "namespace"},
		{"bad secret name", func(in *EgressInput) { in.SecretName = "Run/1" }, "", "secret name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := baseInput()
			tc.set(&in)
			rules, err := EgressRules(in)
			if err == nil {
				t.Fatalf("want an error, got %v", flatten(t, rules))
			}
			if rules != nil {
				t.Errorf("rules must be nil on error")
			}
			if tc.leak != "" && strings.Contains(err.Error(), tc.leak) {
				t.Errorf("error repeats user info: %v", err)
			}
			if !strings.Contains(err.Error(), tc.wants) {
				t.Errorf("error %q does not name %q", err, tc.wants)
			}
		})
	}
}

// Substrate allows one rule per host and port, and one rule carries one
// header per name. These cases can be kept or must be refused.
func TestEgressSharedHost(t *testing.T) {
	t.Parallel()
	t.Run("git host is the anthropic model host: one rule, two headers", func(t *testing.T) {
		t.Parallel()
		in := baseInput()
		in.BaseURL = "https://git.example.com:443/v1"
		rules, err := EgressRules(in)
		if err != nil {
			t.Fatal(err)
		}
		checkRulesLikeSubstrate(t, rules)
		var onGit flatRule
		for _, f := range flatten(t, rules) {
			if f.Host == "git.example.com" {
				onGit = f
			}
		}
		if len(onGit.Headers) != 2 {
			t.Fatalf("want x-api-key and Authorization on one rule, got %v", onGit)
		}
		after := flatten(t, WithoutGit(rules, []string{"git.example.com", "git.example.org"}))
		var kept flatRule
		for _, f := range after {
			if f.Host == "git.example.com" {
				kept = f
			}
			if f.Host == "git.example.org" {
				t.Errorf("the linked host rule must be gone")
			}
		}
		if len(kept.Headers) != 1 || kept.Headers[0].Header != "x-api-key" {
			t.Errorf("the model credential must stay and the git one go, got %v", kept)
		}
	})
	t.Run("git host is the callback host on the same port: refused", func(t *testing.T) {
		t.Parallel()
		in := baseInput()
		in.GitURLs = []string{"https://pergent.example.com/a.git"}
		rules, err := EgressRules(in)
		if err == nil || rules != nil {
			t.Fatalf("want an error, got %v", rules)
		}
		if !strings.Contains(err.Error(), "Authorization") || !strings.Contains(err.Error(), "git") || !strings.Contains(err.Error(), "callback") {
			t.Errorf("error should name both uses: %v", err)
		}
	})
	t.Run("git host is the callback host on another port: two rules", func(t *testing.T) {
		t.Parallel()
		in := baseInput()
		in.CallbackURL = "https://git.example.com:8443"
		rules, err := EgressRules(in)
		if err != nil {
			t.Fatal(err)
		}
		checkRulesLikeSubstrate(t, rules)
		after := WithoutGit(rules, []string{"git.example.com", "git.example.org"})
		got := flatten(t, after)
		if len(got) != 2 || got[0].Port != 8443 || got[1].Host != "api.anthropic.com" {
			t.Errorf("callback and model must stay: %v", got)
		}
	})
	t.Run("model host is the callback host with the same header: refused", func(t *testing.T) {
		t.Parallel()
		in := baseInput()
		in.Provider = "openai"
		in.BaseURL = "https://pergent.example.com/v1"
		if _, err := EgressRules(in); err == nil {
			t.Fatal("want an error")
		}
	})
	t.Run("same host and port, one http one https: refused", func(t *testing.T) {
		t.Parallel()
		in := baseInput()
		in.CallbackURL = "http://git.example.com:443"
		if _, err := EgressRules(in); err == nil {
			t.Fatal("want an error")
		}
	})
	t.Run("two git URLs on one host and port: one rule", func(t *testing.T) {
		t.Parallel()
		in := baseInput()
		in.GitURLs = []string{"https://git.example.com/a.git", "https://git.example.com/b.git"}
		rules, err := EgressRules(in)
		if err != nil {
			t.Fatal(err)
		}
		checkRulesLikeSubstrate(t, rules)
		if len(rules) != 3 {
			t.Errorf("want 3 rules, got %d", len(rules))
		}
	})
}

func TestWithoutGit(t *testing.T) {
	t.Parallel()
	rules, err := EgressRules(baseInput())
	if err != nil {
		t.Fatal(err)
	}
	before := flatten(t, rules)
	after := WithoutGit(rules, []string{"Git.Example.com", "git.example.org"})
	got := flatten(t, after)
	want := []flatRule{before[0], before[1]}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("after = %v, want %v", got, want)
	}
	checkRulesLikeSubstrate(t, after)
	// The input is not changed.
	if !reflect.DeepEqual(flatten(t, rules), before) {
		t.Errorf("WithoutGit changed its input")
	}
	// No git credential is left anywhere.
	for _, f := range got {
		for _, h := range f.Headers {
			if strings.HasSuffix(h.URI, "/"+KeyGitBasic) {
				t.Errorf("git credential still present: %v", f)
			}
		}
	}
	// A rule list without git rules comes back the same.
	if again := flatten(t, WithoutGit(after, []string{"git.example.com"})); !reflect.DeepEqual(again, want) {
		t.Errorf("second call = %v", again)
	}
	if got := WithoutGit(nil, nil); len(got) != 0 {
		t.Errorf("nil in, got %v", got)
	}
}

// A git credential on a host that is not in the list is still removed: the
// agent must never start with one.
func TestWithoutGitUnlistedHost(t *testing.T) {
	t.Parallel()
	rules, err := EgressRules(baseInput())
	if err != nil {
		t.Fatal(err)
	}
	got := flatten(t, WithoutGit(rules, nil))
	if len(got) != 2 {
		t.Errorf("want callback and model only, got %v", got)
	}
}

// A Basic header on a listed git host goes even when it names another secret.
func TestWithoutGitBasicOnGitHost(t *testing.T) {
	t.Parallel()
	rule := &ateapi.EgressRule{Https: &ateapi.HttpsRule{
		Hostnames: []string{"git.example.com"},
		Ports:     &ateapi.Ports{Numbers: []int32{443}},
		Effects: &ateapi.HttpRuleEffects{ReplaceHeaders: []*ateapi.CredentialHeader{
			{Header: "Authorization", Prefix: "Basic ", CredentialUri: uriBase + "other"},
		}},
	}}
	if got := WithoutGit([]*ateapi.EgressRule{rule}, []string{"git.example.com"}); len(got) != 0 {
		t.Errorf("got %v", got)
	}
}
