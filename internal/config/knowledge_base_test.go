package config

import "testing"

func TestKnowledgeBaseImage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		image  string
		reason string // "" means no refusal
	}{
		{"ghcr.io/x/pergent:v0.17.0", ""},
		{"ghcr.io/x/pergent:v0.18.1", ""},
		{"ghcr.io/x/pergent:v0.16.0", `image tag "v0.16.0" is older than v0.17.0, the first pergent that reads them`},
		{"ghcr.io/x/pergent:latest", `image tag "latest" is not a version (vX.Y.Z); they need v0.17.0 or later`},
		{"ghcr.io/x/pergent", "the image has no tag, so its pergent version is not known; they need v0.17.0 or later"},
	} {
		ok, reason := KnowledgeBaseImage(tc.image)
		if ok != (tc.reason == "") || reason != tc.reason {
			t.Errorf("KnowledgeBaseImage(%q) = %v, %q; want %v, %q", tc.image, ok, reason, tc.reason == "", tc.reason)
		}
	}
}
