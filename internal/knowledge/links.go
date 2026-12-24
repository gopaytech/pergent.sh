// Package knowledge finds the links to docs in a change's title and
// description, and matches them with the link patterns of the knowledge
// sources. It needs no database and no network.
package knowledge

import (
	"strings"
	"unicode"
)

// Links returns every http and https link of the title and then of the
// description, as written, in order, each one once. Links inside HTML comments
// are skipped: nobody sees them on the page.
//
// The text can come from anyone, so the work stays linear in its length.
func Links(title, description string) []string {
	var links []string
	seen := map[string]bool{}
	for _, text := range []string{title, description} {
		text = withoutComments(text)
		for i := 0; i < len(text); i++ {
			scheme := schemeLen(text[i:])
			if scheme == 0 || (i > 0 && isASCIIAlnum(text[i-1])) {
				continue
			}
			end := len(text)
			if n := strings.IndexFunc(text[i:], endsLink); n >= 0 {
				end = i + n
			}
			link := trimLink(text[i:end])
			if len(link) > scheme && !seen[link] {
				seen[link] = true
				links = append(links, link)
			}
			i = end - 1
		}
	}
	return links
}

// withoutComments puts a space in place of every HTML comment. A comment that
// is never closed hides the rest of the text.
func withoutComments(s string) string {
	var b strings.Builder
	for {
		start := strings.Index(s, "<!--")
		if start < 0 {
			b.WriteString(s)
			return b.String()
		}
		b.WriteString(s[:start])
		b.WriteByte(' ')
		// The search starts at the two dashes of the opening: <!--> is a whole
		// comment.
		end := strings.Index(s[start+2:], "-->")
		if end < 0 {
			return b.String()
		}
		s = s[start+2+end+3:]
	}
}

// schemeLen returns the length of the "http://" or "https://" that s starts
// with, in any case, or 0.
func schemeLen(s string) int {
	for _, scheme := range []string{"http://", "https://"} {
		if len(s) >= len(scheme) && strings.EqualFold(s[:len(scheme)], scheme) {
			return len(scheme)
		}
	}
	return 0
}

// isASCIIAlnum reports whether c is an ASCII letter or digit. Letters of other
// scripts don't count: Chinese text often has no space before a link.
func isASCIIAlnum(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9'
}

func endsLink(r rune) bool {
	return unicode.IsSpace(r) || unicode.IsControl(r) || strings.ContainsRune("<>\"`[]|，。、；：！？（）「」『』【】《》", r)
}

// trimLink cuts the punctuation and markdown marks that follow a link, and each
// ")" at the end that no "(" in the link opens.
func trimLink(s string) string {
	// Counted once, so many ")" at the end stay cheap.
	unmatched := strings.Count(s, ")") - strings.Count(s, "(")
	for s != "" {
		switch s[len(s)-1] {
		case '.', ',', ';', ':', '!', '?', '*', '\'':
		case ')':
			if unmatched <= 0 {
				return s
			}
			unmatched--
		default:
			return s
		}
		s = s[:len(s)-1]
	}
	return s
}
