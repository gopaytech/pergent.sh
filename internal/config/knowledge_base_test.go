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
		{"ghcr.io/x/pergent:v0.16.0", `image tag "v0.16.0" is older than v0.17.0, the first pergent that supports this`},
		{"ghcr.io/x/pergent:latest", `image tag "latest" is not a version (vX.Y.Z); this needs v0.17.0 or later`},
		{"ghcr.io/x/pergent", "the image has no tag, so its pergent version is not known; this needs v0.17.0 or later"},
	} {
		ok, reason := KnowledgeBaseImage(tc.image)
		if ok != (tc.reason == "") || reason != tc.reason {
			t.Errorf("KnowledgeBaseImage(%q) = %v, %q; want %v, %q", tc.image, ok, reason, tc.reason == "", tc.reason)
		}
	}
}

// The note names the version, not why the image was refused.
func TestKnowledgeBaseImageNote(t *testing.T) {
	t.Parallel()
	const old = "Knowledge base needs pergent v0.17.0 or newer"
	for image, want := range map[string]string{
		"ghcr.io/x/pergent:v0.17.0": "",
		"ghcr.io/x/pergent:v0.16.0": old,
		"ghcr.io/x/pergent":         old,
		"":                          old,
	} {
		if got := KnowledgeBaseImageNote(image); got != want {
			t.Errorf("%q: %q, want %q", image, got, want)
		}
	}
}

// An install that sets no image can read docs.
func TestDefaultImageReadsKnowledgeBase(t *testing.T) {
	t.Parallel()
	if note := KnowledgeBaseImageNote(defaultImage); note != "" {
		t.Errorf("the default image %s refused: %s", defaultImage, note)
	}
}
