package knowledge

import "testing"

func TestWithoutComments(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{
		"no comment":            "no comment",
		"a<!-- b -->c":          "a c",
		"a<!-- b\n --><!--c-->": "a  ",
		"<!-->a":                " a",
		"a <!-- never closed":   "a  ",
		"a --> b":               "a --> b",
	} {
		if got := withoutComments(text); got != want {
			t.Errorf("%q: %q, want %q", text, got, want)
		}
	}
}
