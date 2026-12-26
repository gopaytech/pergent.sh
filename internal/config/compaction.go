package config

// CompactionMinVersion is the first pergent release that reads
// PERGENT_COMPACTION, as "vX.Y.Z". An older pergent ignores it, so an image
// below it does not get it, and "" refuses every image.
var CompactionMinVersion = "v0.18.0"

// CompactionImage says whether image runs a pergent that can compact a full
// context. reason is the refusal's text, "" when it passes. It names the tag
// only, never the registry.
func CompactionImage(image string) (ok bool, reason string) {
	return imageGate(image, CompactionMinVersion)
}
