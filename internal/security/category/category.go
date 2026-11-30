// Package category maps a finding's rule to one of the scan categories.
//
// A rule is written FILE.md#Class name. The 8 core categories match the
// whole rule. The 10 domain categories match only the file part.
package category

import "fmt"

// Other is the derived category of a rule that matches no key. It is never
// picked and never stored in a scan's categories.
const Other = "other"

type entry struct {
	Key   string
	Label string
	File  string
	Class string // empty for a domain key
}

const attackFile = "ATTACK-CLASSES.md"

var table = []entry{
	{"injection", "Injection", attackFile, "Injection"},
	{"access-control", "Access control", attackFile, "Access control"},
	{"resource-file", "Resource and file handling", attackFile, "Resource and file handling"},
	{"crypto-secrets", "Cryptography and secrets", attackFile, "Cryptography and secrets"},
	{"business-logic", "Business logic", attackFile, "Business logic"},
	{"feature-abuse", "Feature abuse and data leakage", attackFile, "Feature abuse and data leakage"},
	{"chained", "Chained vulnerabilities", attackFile, "Chained vulnerabilities and trust boundaries"},
	{"obvious", "Obvious things", attackFile, "Obvious things"},
	{"web-auth", "Web and auth", "WEB-PROTOCOL-AND-AUTH.md", ""},
	{"client-side", "Client-side", "CLIENT-SIDE.md", ""},
	{"cloud-deployment", "Cloud and deployment", "CLOUD-AND-DEPLOYMENT.md", ""},
	{"supply-chain", "Supply chain", "SUPPLY-CHAIN-AND-RELEASE.md", ""},
	{"ai-llm", "AI and LLM", "AI-AND-LLM.md", ""},
	{"data-isolation", "Data isolation", "DATA-ISOLATION-AND-LIFECYCLE.md", ""},
	{"protocols-rpc", "Protocols and RPC", "PROTOCOLS-RPC-AND-MESSAGING.md", ""},
	{"resource-exhaustion", "Resource exhaustion", "RESOURCE-EXHAUSTION-AND-AVAILABILITY.md", ""},
	{"memory-safety", "Memory safety", "MEMORY-SAFETY-AND-BINARY.md", ""},
	{"desktop-mobile", "Desktop and mobile", "DESKTOP-MOBILE-AND-LOCAL-IPC.md", ""},
}

// Keys holds the category keys in contract order.
var Keys []string

var (
	byKey  = map[string]entry{}
	byRule = map[string]string{} // lower-cased whole rule -> key (core keys)
	byFile = map[string]string{} // lower-cased file -> key (domain keys)
)

func init() {
	for _, e := range table {
		Keys = append(Keys, e.Key)
		byKey[e.Key] = e
		if e.Class == "" {
			byFile[lowerASCII(e.File)] = e.Key
		} else {
			byRule[lowerASCII(e.File+"#"+e.Class)] = e.Key
		}
	}
}

// Label returns the label of a key: "Other" for other, "" for an unknown key.
func Label(key string) string {
	if key == Other {
		return "Other"
	}
	return byKey[key].Label
}

// Domain reports whether key is one of the 10 file keys.
func Domain(key string) bool {
	e, ok := byKey[key]
	return ok && e.Class == ""
}

// Of returns the category key of a rule, or Other.
func Of(rule string) string {
	r := lowerASCII(trimASCII(rule))
	if k, ok := byRule[r]; ok {
		return k
	}
	file := r
	for i := 0; i < len(r); i++ {
		if r[i] == '#' {
			file = r[:i]
			break
		}
	}
	if k, ok := byFile[file]; ok {
		return k
	}
	return Other
}

// Normalize trims each key and returns them in contract order. It returns nil
// for no keys, and an error for an unknown key, other, or a duplicate.
func Normalize(keys []string) ([]string, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	seen := map[string]bool{}
	for _, k := range keys {
		k = trimASCII(k)
		if k == Other {
			return nil, fmt.Errorf("%q is not a category you can pick", k)
		}
		if _, ok := byKey[k]; !ok {
			return nil, fmt.Errorf("%q is not a category key", k)
		}
		if seen[k] {
			return nil, fmt.Errorf("category %q is listed twice", k)
		}
		seen[k] = true
	}
	out := make([]string, 0, len(seen))
	for _, k := range Keys {
		if seen[k] {
			out = append(out, k)
		}
	}
	return out, nil
}

const spaces = " \t\n\r\v\f"

func trimASCII(s string) string {
	isSpace := func(b byte) bool {
		for i := 0; i < len(spaces); i++ {
			if spaces[i] == b {
				return true
			}
		}
		return false
	}
	for len(s) > 0 && isSpace(s[0]) {
		s = s[1:]
	}
	for len(s) > 0 && isSpace(s[len(s)-1]) {
		s = s[:len(s)-1]
	}
	return s
}

// lowerASCII lower-cases ASCII letters only, like the SQL translate copy.
func lowerASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}
