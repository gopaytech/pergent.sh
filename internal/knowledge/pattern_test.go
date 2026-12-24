package knowledge

import (
	"maps"
	"slices"
	"testing"
)

func mustParse(t *testing.T, s string) Pattern {
	t.Helper()
	p, err := ParsePattern(s)
	if err != nil {
		t.Fatalf("%s: %v", s, err)
	}
	return p
}

func TestPatternMatch(t *testing.T) {
	t.Parallel()
	const k = "https://a.example/browse/{key}"
	key := map[string]string{"key": "PROJ-1"}
	for _, c := range []struct {
		pattern, link string
		want          map[string]string // nil: no match
	}{
		{k, "https://A.example/browse/PROJ-1?x=1#c", key},
		{k, "https://a.example/browse/PROJ-1/", key},
		{k, "https://a.example/browse/", nil},
		{k, "https://a.example/browse//", nil},
		{k, "https://a.example/browse/PROJ-1/more", nil},
		{k, "https://a.example/Browse/PROJ-1", nil},
		{k, "http://a.example/browse/PROJ-1", nil},
		{k, "https://a.example:8443/browse/PROJ-1", nil},
		{k, "https://u:p@a.example/browse/PROJ-1", nil},
		{k, "a.example/browse/PROJ-1", nil},
		{"https://a.example/pages/{id}/**", "https://a.example/pages/12", map[string]string{"id": "12"}},
		{"https://a.example/pages/{id}/**", "https://a.example/pages/12/Payment+PRD", map[string]string{"id": "12"}},
		{"https://a.example/pages/{id}/**", "https://a.example/pages/12/a/b", map[string]string{"id": "12"}},
		{"https://a.example/pages/{id}/**", "https://a.example/pages", nil},
		{"https://a.example/docs/*-rfc/{id}", "https://a.example/docs/pay-rfc/7", map[string]string{"id": "7"}},
		{"https://a.example/docs/*-rfc/{id}", "https://a.example/docs/pay-prd/7", nil},
		{"https://a.example/d/{id}?tab=1", "https://a.example/d/a%2Fb", map[string]string{"id": "a/b"}},
		{"https://a.example/d/{id}", "https://a.example/d/..", nil},
		{"https://a.example/d/{id}", "https://a.example/d/%2E%2E", nil},
		{"https://a.example/d/{id}", "https://a.example/d/a%2F..%2Fb", nil},
		{"https://a.example/d/{id}", "https://a.example/d/.", nil},
		{"https://a.example/d/{id}", "https://a.example/d/a%5C..%5Cb", nil},
		{"https://a.example/d/{id}", "https://a.example/d/..%5C", nil},
		{"https://a.example/d/{id}", "https://a.example/d/..a.", map[string]string{"id": "..a."}},
		{"https://a.example/d/{id}", "https://a.example/d/%252E%252E%2Fx", nil},
		{"https://a.example/d/{id}", "https://a.example/d/.%09.", nil},
		{"https://a.example/d/{id}", "https://a.example/d/a%3Fx", nil},
		{"https://a.example/d/{id}", "https://a.example/d/a%23x", nil},
		{"https://a.example/d/{id}", "https://a.example/d/a%5Cb", nil},
		{"https://a.example/d/{id}", "https://a.example/d/a%00", nil},
		{"https://a.example/d/{id}", "https://a.example/d/a%zz", nil},
		{"https://a.example/d/**", "https://a.example/d/../x", nil},
		{"https://a.example/d/**", "https://a.example/d/12/%2e%2e/99", nil},
		{"https://a.example/d/**", "https://a.example/d/12/.", nil},
		{"https://a.example/d/**", "https://a.example/d/12/a%2F..%2Fb", nil},
		{"https://a.example/d/**", "https://a.example/d/12/a%5C..", nil},
		{"https://a.example/d/{id}/**", "https://a.example/d/../x", nil},
		{"https://a.example/d/{id}/**", "https://a.example/d/12/%2e%2e/99", nil},
		{"https://a.example/d/{id}/**", "https://a.example/d/12/.", nil},
		{"https://a.example/d/{id}/**", "https://a.example/d/12/a%2F..%2Fb", nil},
		{"https://a.example/d/{id}/**", "https://a.example/d/12/a%5C..", nil},
		{"https://a.example/d/*/x", "https://a.example/d/%2E./x", nil},
		// A broken escape next to a good one: a lenient server could read "..".
		{"https://docs.example.com/public/**", "https://docs.example.com/public/%2e%2e%2fprivate%zz/1", nil},
		{"https://a.example/d/*", "https://a.example/d/a%zz", nil},
		{"https://a.example/100%", "https://a.example/100%", nil},
		{"https://a.example/100%", "https://a.example/100%25", map[string]string{}},
		{"https://a.example/.*/..a", "https://a.example/.b/..a", map[string]string{}},
		// A character outside ASCII must not turn %2F back into a path split.
		{"https://a.example/d/{id}", "https://a.example/d/é%2Fb", map[string]string{"id": "é/b"}},
		{"https://a.example/a b/a*c*c", "https://a.example/a%20b/acbc", map[string]string{}},
		{"https://a.example/a*c*c", "https://a.example/ac", nil},
		{"https://a.example/%2A", "https://a.example/x", nil},
	} {
		p := mustParse(t, c.pattern)
		got, ok := p.Match(c.link)
		if ok != (c.want != nil) || !maps.Equal(got, c.want) {
			t.Errorf("%s with %s: %v %v, want %v", c.pattern, c.link, got, ok, c.want)
		}
	}
	p := mustParse(t, " https://a.example/{space}/pages/{id} ")
	if got := p.Names(); !slices.Equal(got, []string{"space", "id"}) {
		t.Errorf("names: %q", got)
	}
	if got := p.String(); got != "https://a.example/{space}/pages/{id}" {
		t.Errorf("string: %q", got)
	}
}

func TestParsePatternErrors(t *testing.T) {
	t.Parallel()
	for s, want := range map[string]string{
		"a.example/{key}":               "a link pattern starts with https:// or http://",
		"https:///x":                    "a link pattern needs a host",
		"https://u@a.example/x":         "a link pattern can't hold a user name",
		"https://*.example/x":           "the host of a link pattern can't hold * or {...}",
		"https://{h}/x":                 "the host of a link pattern can't hold * or {...}",
		"https://a.example/x-{key}":     "a placeholder must be a whole part of the path",
		"https://a.example/{my key}":    "a placeholder name has only letters, digits and _",
		"https://a.example/{key}/{key}": "the placeholder {key} is used twice",
		"https://a.example/{url}":       "{url} is the whole link; give the placeholder another name",
		"https://a.example/**/x":        "** can only be the last part of a link pattern",
		"https://a.example/a/../b":      "a link pattern can't hold a . or .. part",
		"https://a.example/a/.":         "a link pattern can't hold a . or .. part",
		"https://a.example/%2E%2e/{id}": "a link pattern can't hold a . or .. part",
		"https://a.example/a%2F..%5C*":  "a link pattern can't hold a . or .. part",
	} {
		if _, err := ParsePattern(s); err == nil || err.Error() != want {
			t.Errorf("%s: %v, want %q", s, err, want)
		}
	}
}

func TestPatternOverlaps(t *testing.T) {
	t.Parallel()
	const h = "https://a.example"
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{h + "/browse/{key}", h + "/browse/PROJ-1", true},
		{h + "/d/**", h + "/d", true},
		{h + "/d/**", h + "/d/{id}/edit", true},
		{h + "/d/**", h + "/**", true},
		{h + "/a*c", h + "/ab*", true},
		{h + "/*a*", h + "/*b*", true},
		{h + "/{id}", h + "/*", true},
		{h, h + "/", true},
		{h + "/x", "https://A.EXAMPLE/x", true},
		{h + "/browse/{key}", h + "/issues/{key}", false},
		{h + "/a*c", h + "/b*", false},
		{h + "/{id}", h, false},
		{h + "/d/{id}/**", h + "/d", false},
		{h + "/x", "https://b.example/x", false},
		{h + "/x", h + ":8443/x", false},
		{h + "/x", "http://a.example/x", false},
	} {
		a, b := mustParse(t, c.a), mustParse(t, c.b)
		if got, back := a.Overlaps(b), b.Overlaps(a); got != c.want || back != c.want {
			t.Errorf("%s with %s: %v and %v, want %v", c.a, c.b, got, back, c.want)
		}
	}
}
