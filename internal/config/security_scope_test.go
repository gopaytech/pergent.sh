package config

import (
	"strings"
	"testing"
)

func TestSecurityScopeImage(t *testing.T) {
	for _, tc := range []struct {
		min, image string
		ok         bool
		reason     string // a substring; "" means no refusal
	}{
		{"", "ghcr.io/x/pergent:v0.15.0", false, "no pergent image supports this yet"},
		{"", "ghcr.io/x/pergent:v99.0.0", false, "no pergent image supports this yet"},
		{"v0.15.0", "ghcr.io/x/pergent:v0.15.0", true, ""},
		{"v0.15.0", "ghcr.io/x/pergent:v0.15.1", true, ""},
		{"v0.15.0", "ghcr.io/x/pergent:v0.14.0", false, `image tag "v0.14.0" is older than v0.15.0, the first pergent that supports this`},
		{"v0.15.0", "ghcr.io/x/pergent:main", false, `image tag "main" is not a version (vX.Y.Z); this needs v0.15.0 or later`},
		{"v0.15.0", "ghcr.io/x/pergent@sha256:abc123", false, "the image has no tag, so its pergent version is not known; this needs v0.15.0 or later"},
		{"v0.15.0", "host:5000/pergent", false, "no tag"},
	} {
		old := SecurityScopeMinVersion
		SecurityScopeMinVersion = tc.min
		ok, reason := SecurityScopeImage(tc.image)
		SecurityScopeMinVersion = old
		if ok != tc.ok || (tc.ok && reason != "") || (!tc.ok && !strings.Contains(reason, tc.reason)) {
			t.Errorf("SecurityScopeImage(%q) with floor %q = %v, %q; want %v, %q", tc.image, tc.min, ok, reason, tc.ok, tc.reason)
		}
		if strings.Contains(reason, "ghcr.io") || strings.Contains(reason, "host:5000") {
			t.Errorf("SecurityScopeImage(%q) reason %q names the image", tc.image, reason)
		}
	}
}
