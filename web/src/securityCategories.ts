// The scan categories. This list is the same as internal/security/category in
// the service: the same keys, labels and order. A Go test checks that, so edit
// both together. domain is true for the 10 keys that match a whole skill file.
import type { CategoryKey } from "./api";

export const securityCategories: readonly { key: CategoryKey; label: string; domain: boolean }[] = [
  { key: "injection", label: "Injection", domain: false },
  { key: "access-control", label: "Access control", domain: false },
  { key: "resource-file", label: "Resource and file handling", domain: false },
  { key: "crypto-secrets", label: "Cryptography and secrets", domain: false },
  { key: "business-logic", label: "Business logic", domain: false },
  { key: "feature-abuse", label: "Feature abuse and data leakage", domain: false },
  { key: "chained", label: "Chained vulnerabilities", domain: false },
  { key: "obvious", label: "Obvious things", domain: false },
  { key: "web-auth", label: "Web and auth", domain: true },
  { key: "client-side", label: "Client-side", domain: true },
  { key: "cloud-deployment", label: "Cloud and deployment", domain: true },
  { key: "supply-chain", label: "Supply chain", domain: true },
  { key: "ai-llm", label: "AI and LLM", domain: true },
  { key: "data-isolation", label: "Data isolation", domain: true },
  { key: "protocols-rpc", label: "Protocols and RPC", domain: true },
  { key: "resource-exhaustion", label: "Resource exhaustion", domain: true },
  { key: "memory-safety", label: "Memory safety", domain: true },
  { key: "desktop-mobile", label: "Desktop and mobile", domain: true },
];

// categoryLabel is the label of a key: "Other" for other, the key for an
// unknown one.
export function categoryLabel(key: string): string {
  if (key === "other") return "Other";
  return securityCategories.find((c) => c.key === key)?.label ?? key;
}

// categoriesText is "Full" for a scan with no categories, else the labels
// joined by ", ".
export function categoriesText(keys: string[]): string {
  if (keys.length === 0) return "Full";
  return keys.map(categoryLabel).join(", ");
}
