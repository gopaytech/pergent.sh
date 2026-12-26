package config

import (
	"strings"
	"testing"
)

func TestCompactionImage(t *testing.T) {
	old := CompactionMinVersion
	t.Cleanup(func() { CompactionMinVersion = old })
	for _, tc := range []struct {
		min, image string
		ok         bool
		reason     string // a substring; "" means no refusal
	}{
		{"v0.18.0", "ghcr.io/x/pergent:v0.17.0", false, `image tag "v0.17.0" is older than v0.18.0`},
		{"v0.18.0", "ghcr.io/x/pergent:v0.18.0", true, ""},
		{"v0.18.0", "ghcr.io/x/pergent:v0.19.0", true, ""},
		{"v0.18.0", "ghcr.io/x/pergent:main", false, `image tag "main" is not a version`},
		{"v0.18.0", "ghcr.io/x/pergent@sha256:abc123", false, "the image has no tag"},
		{"v0.18.0", "ghcr.io/x/pergent:v0.18.0@sha256:abc123", true, ""},
		{"v0.18.0", "ghcr.io/x/pergent:v0.18.0-rc1", false, `image tag "v0.18.0-rc1"`},
		{"", "ghcr.io/x/pergent:v0.18.0", false, "no pergent image supports this yet"},
	} {
		CompactionMinVersion = tc.min
		ok, reason := CompactionImage(tc.image)
		if ok != tc.ok || (tc.ok && reason != "") || (!tc.ok && !strings.Contains(reason, tc.reason)) {
			t.Errorf("CompactionImage(%q) with floor %q = %v, %q; want %v, %q", tc.image, tc.min, ok, reason, tc.ok, tc.reason)
		}
	}
	if old != "v0.18.0" {
		t.Errorf("CompactionMinVersion = %q, want v0.18.0", old)
	}
	CompactionMinVersion = old
	for _, image := range []string{defaultImage, defaultSecurityImage} {
		if ok, reason := CompactionImage(image); !ok {
			t.Errorf("the default image %s refused: %s", image, reason)
		}
	}
}
