package knowledge

import (
	"slices"
	"strings"
	"testing"
)

func TestLinks(t *testing.T) {
	t.Parallel()
	const a = "https://a.example/x"
	for name, c := range map[string]struct {
		text string
		want []string
	}{
		"sentence":            {"See " + a + ". Also " + a + "2, " + a + "3; " + a + "4:", []string{a, a + "2", a + "3", a + "4"}},
		"markdown":            {"[t](" + a + ") <" + a + "2> **" + a + "3** |" + a + "4|", []string{a, a + "2", a + "3", a + "4"}},
		"own brackets":        {"(" + a + "_(y))", []string{a + "_(y)"}},
		"text after markdown": {"[t](" + a + ")的 [t](" + a + "2)/[t](" + a + "3)'s", []string{a, a + "2", a + "3"}},
		"quotes and joiners":  {"“" + a + "” " + a + "2… ‘" + a + "3’s " + a + "4\u200bz", []string{a, a + "2", a + "3", a + "4"}},
		"code":                {"`" + a + "`", []string{a}},
		"full-width marks":    {"见" + a + "。（" + a + "2）", []string{a, a + "2"}},
		"query and fragment":  {a + "?q=1&r=2#top", []string{a + "?q=1&r=2#top"}},
		"twice":               {a + " " + a, []string{a}},
		"hidden":              {"<!-- " + a + " -->" + a + "2 <!-- " + a + "3", []string{a + "2"}},
		"empty comment":       {"<!-->" + a, []string{a}},
		"inside a word":       {"xhttps://a.example/x", nil},
		"capitals":            {"HTTPS://a.example/x", []string{"HTTPS://a.example/x"}},
		"control character":   {a + "\x00y", []string{a}},
		"scheme alone":        {"https://. http://", nil},
		"many brackets":       {a + strings.Repeat(")", 1<<20), []string{a}},
	} {
		if got := Links("", c.text); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	if got := Links(a+"1", a+"2 "+a+"1"); !slices.Equal(got, []string{a + "1", a + "2"}) {
		t.Errorf("title first: %q", got)
	}
}
