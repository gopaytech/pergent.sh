import type { UsageTokensView } from "./api";

// Kind is one of the 5 token kinds a review uses.
export type Kind = "in" | "cacheRead" | "cacheWrite" | "out" | "reasoning";

// KINDS are the kinds in the one order every usage page shows them. fill and
// dot are whole Tailwind class names (not built from the key) so Tailwind
// finds them.
export const KINDS: readonly { key: Kind; label: string; fill: string; dot: string }[] = [
  { key: "in", label: "Input", fill: "fill-chart-in", dot: "bg-chart-in" },
  { key: "cacheRead", label: "Cache read", fill: "fill-chart-cache-read", dot: "bg-chart-cache-read" },
  { key: "cacheWrite", label: "Cache write", fill: "fill-chart-cache-write", dot: "bg-chart-cache-write" },
  { key: "out", label: "Output", fill: "fill-chart-out", dot: "bg-chart-out" },
  { key: "reasoning", label: "Reasoning", fill: "fill-chart-reasoning", dot: "bg-chart-reasoning" },
];

// sumKinds adds up the tokens of the kinds that are on.
export function sumKinds(t: UsageTokensView, on: readonly Kind[]): number {
  return on.reduce((sum, k) => sum + t[k], 0);
}

// shareText is part of whole as a percent. A small share never shows as 0%
// and a large one never as 100%, unless it really is.
export function shareText(part: number, whole: number): string {
  if (whole <= 0) return "—";
  if (part <= 0) return "0%";
  if (part >= whole) return "100%";
  const pct = (part / whole) * 100;
  if (pct < 1) return "<1%";
  if (pct > 99) return ">99%";
  return `${Math.round(pct)}%`;
}

// parseKinds reads the kinds from the address, in the fixed order. Unknown
// names are dropped; no known name means all kinds are on.
export function parseKinds(raw: string | null): Kind[] {
  const all = KINDS.map((k) => k.key);
  if (!raw) return all;
  const asked = new Set(raw.split(","));
  const on = all.filter((k) => asked.has(k));
  return on.length > 0 ? on : all;
}

// kindsParam is the address value for the kinds, or null when all are on.
export function kindsParam(on: readonly Kind[]): string | null {
  return on.length === KINDS.length ? null : on.join(",");
}
