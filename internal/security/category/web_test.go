package category

import (
	"os"
	"regexp"
	"testing"
)

// TestWebCategoriesMatchGo keeps the dashboard's category list the same as
// the Go table: same keys, same order, same labels, same domain flags.
func TestWebCategoriesMatchGo(t *testing.T) {
	src, err := os.ReadFile("../../../web/src/securityCategories.ts")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`\{ key: "([^"]+)", label: "([^"]+)", domain: (true|false) \}`)
	got := re.FindAllStringSubmatch(string(src), -1)
	if len(got) != len(Keys) {
		t.Fatalf("web has %d categories, Go has %d", len(got), len(Keys))
	}
	for i, m := range got {
		key := Keys[i]
		if m[1] != key {
			t.Errorf("entry %d: web key %q, Go key %q", i, m[1], key)
			continue
		}
		if m[2] != Label(key) {
			t.Errorf("%s: web label %q, Go label %q", key, m[2], Label(key))
		}
		if (m[3] == "true") != Domain(key) {
			t.Errorf("%s: web domain %s, Go domain %v", key, m[3], Domain(key))
		}
	}
}
