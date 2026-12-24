package config

// KnowledgeBaseMinVersion is the first pergent release that reads
// PERGENT_KNOWLEDGE_BASE in a review, as "vX.Y.Z". An older pergent ignores
// it, so the docs are not read for an image below it, and "" refuses every
// image.
var KnowledgeBaseMinVersion = "v0.17.0"

// KnowledgeBaseImage says whether image runs a pergent that reads the
// knowledge base file. reason is the refusal's text, "" when it passes. It
// names the tag only, never the registry.
func KnowledgeBaseImage(image string) (ok bool, reason string) {
	return imageGate(image, KnowledgeBaseMinVersion)
}
