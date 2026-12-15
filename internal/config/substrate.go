package config

import (
	"fmt"
	"regexp"

	"github.com/gopaytech/pergent.sh/internal/result"
)

// ActorRunMinVersion is the first pergent release that has the actor-run
// command, which a run on Substrate needs, as "vX.Y.Z".
const ActorRunMinVersion = "v0.16.0"

var imageDigest = regexp.MustCompile(`@sha256:[0-9a-f]{64}$`)

// SubstrateImage says why image cannot run on Substrate, or "" when it can.
// key names the setting, such as "jobs.image", so the reason says which one
// to fix. A run on Substrate needs both a version tag (vX.Y.Z, at or above
// ActorRunMinVersion) and a sha256 digest, as repo:vX.Y.Z@sha256:<64 hex>.
// The reason names the tag only, never the registry.
func SubstrateImage(key, image string) string {
	if !imageDigest.MatchString(image) {
		return fmt.Sprintf("%s needs a sha256 digest, as repo:vX.Y.Z@sha256:<64 hex>.", key)
	}
	if ok, _ := imageGate(image, ActorRunMinVersion); ok {
		return ""
	}
	tag := ImageTag(image)
	if tag == "" {
		return fmt.Sprintf("%s needs a version tag with the digest, as repo:vX.Y.Z@sha256:<64 hex>.", key)
	}
	if atLeast, known := result.VersionAtLeast(tag, ActorRunMinVersion); !known {
		return fmt.Sprintf("%s has the tag %q, which is not a version (vX.Y.Z). Use %s or later.", key, tag, ActorRunMinVersion)
	} else if !atLeast {
		return fmt.Sprintf("%s has the tag %q, which is older than %s. Substrate runs need %s or later.", key, tag, ActorRunMinVersion, ActorRunMinVersion)
	}
	return fmt.Sprintf("%s does not run on Substrate. Use %s or later.", key, ActorRunMinVersion)
}
