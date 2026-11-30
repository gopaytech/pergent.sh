package config

// SecurityScopeMinVersion is the first pergent release that reads
// PERGENT_SCAN_CATEGORIES in a scan, as "vX.Y.Z". An older pergent ignores
// it and scans everything, so an image below it gets no categories, and ""
// refuses every image.
var SecurityScopeMinVersion = "v0.15.0"

// SecurityScopeImage says whether image runs a pergent that reads the scan
// categories. reason is the refusal's text, "" when it passes. It names the
// tag only, never the registry.
func SecurityScopeImage(image string) (ok bool, reason string) {
	return imageGate(image, SecurityScopeMinVersion)
}
