package knowledge

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"unicode"
)

// Pattern is a link pattern such as https://docs.example.com/browse/{key}.
//
// The scheme and the port match as written, and the host matches without case.
// In the path, {name} is one whole part, * is any text inside one part, and **
// at the end is any number of parts. The query and the fragment are ignored.
type Pattern struct {
	text   string
	scheme string // "http://" or "https://"
	host   string // host and port, in lower case
	parts  []part
	rest   bool // the pattern ends with **
}

// part matches one part of a path.
type part struct {
	name string // of a placeholder, or empty
	// chunks is the text between the * of a part that is no placeholder.
	chunks []string
}

// ParsePattern reads a link pattern that a person typed. The error text is
// shown to that person.
func ParsePattern(s string) (Pattern, error) {
	s = strings.TrimSpace(s)
	scheme, host, path, ok := splitLink(s)
	if !ok {
		return Pattern{}, errors.New("a link pattern starts with https:// or http://")
	}
	if host == "" || strings.HasPrefix(host, ":") {
		return Pattern{}, errors.New("a link pattern needs a host")
	}
	if strings.Contains(host, "@") {
		return Pattern{}, errors.New("a link pattern can't hold a user name")
	}
	if strings.ContainsAny(host, "*{}") {
		return Pattern{}, errors.New("the host of a link pattern can't hold * or {...}")
	}
	p := Pattern{text: s, scheme: scheme, host: lowerASCII(host)}
	raw := splitPath(path)
	if n := len(raw); n > 0 && raw[n-1] == "**" {
		raw, p.rest = raw[:n-1], true
	}
	used := map[string]bool{}
	for _, r := range raw {
		if r == "**" {
			return Pattern{}, errors.New("** can only be the last part of a link pattern")
		}
		if !strings.ContainsAny(r, "{}") {
			// Split before unescaping, so %2A is a plain "*".
			chunks := strings.Split(r, "*")
			for i := range chunks {
				chunks[i] = unescape(chunks[i])
			}
			// No link with such a part matches (Match).
			if hasDotPart(strings.Join(chunks, "*")) {
				return Pattern{}, errors.New("a link pattern can't hold a . or .. part")
			}
			p.parts = append(p.parts, part{chunks: chunks})
			continue
		}
		if r[0] != '{' || r[len(r)-1] != '}' || strings.ContainsAny(r[1:len(r)-1], "{}") {
			return Pattern{}, errors.New("a placeholder must be a whole part of the path")
		}
		name := r[1 : len(r)-1]
		switch {
		case !isName(name):
			return Pattern{}, errors.New("a placeholder name has only letters, digits and _")
		case name == "url":
			return Pattern{}, errors.New("{url} is the whole link; give the placeholder another name")
		case used[name]:
			return Pattern{}, fmt.Errorf("the placeholder {%s} is used twice", name)
		}
		used[name] = true
		p.parts = append(p.parts, part{name: name})
	}
	return p, nil
}

// String returns the pattern as typed.
func (p Pattern) String() string { return p.text }

// Names returns the placeholder names, in the order of the pattern.
func (p Pattern) Names() []string {
	var names []string
	for _, pt := range p.parts {
		if pt.name != "" {
			names = append(names, pt.name)
		}
	}
	return names
}

// Match reports whether the pattern matches the link, and returns the text of
// each placeholder, unescaped. A link with a user name or a password never
// matches. A server could build another path from some links, so these don't
// match either: a "." or ".." part anywhere in the path, a broken %xx, which
// some servers read in their own way, and a placeholder value that isPlain
// refuses.
func (p Pattern) Match(link string) (values map[string]string, ok bool) {
	scheme, host, path, ok := splitLink(link)
	if !ok || scheme != p.scheme || lowerASCII(host) != p.host {
		return nil, false
	}
	// Split before unescaping, so %2F stays inside its part.
	parts := splitPath(path)
	if len(parts) < len(p.parts) || (!p.rest && len(parts) > len(p.parts)) {
		return nil, false
	}
	for i := range parts {
		text, err := url.PathUnescape(parts[i])
		if err != nil || hasDotPart(text) {
			return nil, false
		}
		parts[i] = text
	}
	values = map[string]string{}
	for i, pt := range p.parts {
		text := parts[i]
		if !pt.match(text) || (pt.name != "" && !isPlain(text)) {
			return nil, false
		}
		if pt.name != "" {
			values[pt.name] = text
		}
	}
	return values, true
}

// hasDotPart reports whether a part of s is "." or "..". A backslash splits
// parts too: some servers read it as a slash.
func hasDotPart(s string) bool {
	for _, p := range strings.Split(strings.ReplaceAll(s, `\`, "/"), "/") {
		if p == "." || p == ".." {
			return true
		}
	}
	return false
}

// isPlain reports whether a placeholder value holds nothing that a server could
// read as more than text: no second escape, query, fragment, backslash or
// control character.
func isPlain(s string) bool {
	return !strings.ContainsAny(s, `%?#\`) && strings.IndexFunc(s, unicode.IsControl) < 0
}

func (pt part) match(s string) bool {
	if pt.name != "" {
		return s != ""
	}
	first, last := pt.chunks[0], pt.chunks[len(pt.chunks)-1]
	if len(pt.chunks) == 1 {
		return s == first
	}
	if len(s) < len(first)+len(last) || !strings.HasPrefix(s, first) || !strings.HasSuffix(s, last) {
		return false
	}
	// Taking each chunk at its first place needs no going back.
	s = s[len(first) : len(s)-len(last)]
	for _, chunk := range pt.chunks[1 : len(pt.chunks)-1] {
		i := strings.Index(s, chunk)
		if i < 0 {
			return false
		}
		s = s[i+len(chunk):]
	}
	return true
}

// Overlaps reports whether a link may match both patterns. It can say yes when
// none does: it does not look at the values that Match refuses.
func (p Pattern) Overlaps(q Pattern) bool {
	if p.scheme != q.scheme || p.host != q.host {
		return false
	}
	if len(p.parts) > len(q.parts) {
		p, q = q, p
	}
	// q has the same number of parts or more: only ** lets p match those.
	if len(q.parts) > len(p.parts) && !p.rest {
		return false
	}
	// The parts that only q has can always be written in a link, and the ** of
	// p takes them.
	return slices.EqualFunc(p.parts, q.parts[:len(p.parts)], part.overlaps)
}

// Tokens of a part, besides the bytes of its text.
const (
	anyByte = -1 // exactly one byte
	anyText = -2 // zero or more bytes
)

func (pt part) tokens() []int {
	if pt.name != "" {
		return []int{anyByte, anyText}
	}
	var t []int
	for i, chunk := range pt.chunks {
		if i > 0 {
			t = append(t, anyText)
		}
		for _, c := range []byte(chunk) {
			t = append(t, int(c))
		}
	}
	return t
}

// overlaps reports whether some text matches both parts. It walks a table over
// the tokens of both: at[j] says that one text can use up the first i tokens of
// pt and the first j tokens of other.
func (pt part) overlaps(other part) bool {
	a, b := pt.tokens(), other.tokens()
	at, next := make([]bool, len(b)+1), make([]bool, len(b)+1)
	at[0] = true
	for i := 0; ; i++ {
		for j := 0; j <= len(b); j++ {
			if !at[j] {
				continue
			}
			starA := i < len(a) && a[i] == anyText
			starB := j < len(b) && b[j] == anyText
			// An anyText can match nothing.
			if starA {
				next[j] = true
			}
			if starB {
				at[j+1] = true
			}
			// Both take the same next byte. An anyText stays where it is.
			if i == len(a) || j == len(b) || !(a[i] == b[j] || a[i] < 0 || b[j] < 0) {
				continue
			}
			switch {
			case starA && !starB:
				at[j+1] = true
			case starB && !starA:
				next[j] = true
			case !starA && !starB:
				next[j+1] = true
			}
		}
		if i == len(a) {
			return at[len(b)]
		}
		at, next = next, at
		clear(next)
	}
}

// splitLink cuts a link or a pattern into its scheme, its host with the port,
// and its path, all as written. The query and the fragment are dropped.
// url.Parse is not used: it can turn %2F back into a "/".
func splitLink(s string) (scheme, host, path string, ok bool) {
	for _, scheme := range []string{"http://", "https://"} {
		rest, found := strings.CutPrefix(s, scheme)
		if !found {
			continue
		}
		if i := strings.IndexAny(rest, "?#"); i >= 0 {
			rest = rest[:i]
		}
		if i := strings.IndexByte(rest, '/'); i >= 0 {
			return scheme, rest[:i], rest[i:], true
		}
		return scheme, rest, "", true
	}
	return "", "", "", false
}

// splitPath returns the parts of a path, still escaped. One slash at the end is
// ignored.
func splitPath(path string) []string {
	path = strings.TrimSuffix(path, "/")
	if path == "" {
		return nil
	}
	return strings.Split(path[1:], "/")
}

// unescape reads the %xx of a part. A part with a broken one stays as written.
func unescape(s string) string {
	u, err := url.PathUnescape(s)
	if err != nil {
		return s
	}
	return u
}

// lowerASCII lowers only A to Z: no other letter may turn into one of a host.
func lowerASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

func isName(s string) bool {
	for _, c := range []byte(s) {
		if !isASCIIAlnum(c) && c != '_' {
			return false
		}
	}
	return s != ""
}
