package config

import (
	"strings"
	"testing"
)

func TestSubstrateImage(t *testing.T) {
	const d = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	for _, tc := range []struct {
		name, image string
		want        string // substring of the reason; "" means it passes
	}{
		{"tag only", "ghcr.io/x/pergent:v0.16.0", "digest"},
		{"digest only", "ghcr.io/x/pergent@" + d, "tag"},
		{"older tag and digest", "ghcr.io/x/pergent:v0.15.0@" + d, "older than v0.16.0"},
		{"not a version", "ghcr.io/x/pergent:main@" + d, "not a version"},
		{"short digest", "ghcr.io/x/pergent:v0.16.0@sha256:abc123", "digest"},
		{"upper digest", "ghcr.io/x/pergent:v0.16.0@sha256:" + strings.ToUpper("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"), "digest"},
		{"empty", "", "digest"},
		{"good", "ghcr.io/gopaytech/pergent:v0.16.0@" + d, ""},
		{"newer", "ghcr.io/x/pergent:v1.2.3@" + d, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := SubstrateImage("jobs.image", tc.image)
			if tc.want == "" {
				if got != "" {
					t.Fatalf("SubstrateImage = %q, want none", got)
				}
				return
			}
			if !strings.Contains(got, "jobs.image") || !strings.Contains(got, tc.want) {
				t.Fatalf("SubstrateImage = %q, want it to name jobs.image and contain %q", got, tc.want)
			}
		})
	}
	if got := SubstrateImage("jobs.security_image", "x:v0.16.0"); !strings.Contains(got, "jobs.security_image") {
		t.Errorf("reason does not name the key: %q", got)
	}
}

// An install that sets no image can turn Substrate on.
func TestDefaultImagesRunOnSubstrate(t *testing.T) {
	for key, image := range map[string]string{
		"jobs.image":          defaultImage,
		"jobs.security_image": defaultSecurityImage,
	} {
		if got := SubstrateImage(key, image); got != "" {
			t.Errorf("default %s refused: %s", key, got)
		}
	}
	if a, b := ImageTag(defaultImage), ImageTag(defaultSecurityImage); a != b {
		t.Errorf("default tags differ: %q and %q", a, b)
	}
}
