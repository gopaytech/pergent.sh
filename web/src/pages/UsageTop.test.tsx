import { fireEvent, render, screen, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import type { UsageTokensView } from "../api";
import { fiveParts, tok } from "../test/fixtures";
import { type Kind, KINDS } from "../usageKinds";
import { UsageTop } from "./UsageTop";

const all = KINDS.map((k) => k.key);

function setup({ tokens = fiveParts, tests, kinds = all }: { tokens?: UsageTokensView; tests?: UsageTokensView; kinds?: Kind[] } = {}) {
  const onToggle = vi.fn();
  const onAll = vi.fn();
  const view = render(
    <UsageTop tokens={tokens} tests={tests} reviews={7282} daily={[{ day: "2026-12-10", tokens }]} kinds={kinds} onToggle={onToggle} onAll={onAll}>
      <p>under the total</p>
    </UsageTop>,
  );
  const region = screen.getByRole("region", { name: "Totals" });
  const kind = (label: string) => within(region).getByRole("button", { name: new RegExp(`^${label}`) });
  return { onToggle, onAll, region, kind, container: view.container };
}

describe("UsageTop", () => {
  it("shows the total, the reviews and 5 kind buttons, all on", () => {
    const { region, kind } = setup();
    expect(region).toHaveTextContent("604.5k");
    expect(region).toHaveTextContent("tokens · 7,282 reviews");
    expect(region).not.toHaveTextContent("of 5 kinds");
    expect(within(region).queryByRole("button", { name: "Show all" })).toBeNull();
    expect(within(region).getByText("under the total")).toBeInTheDocument();
    const want: [string, string, string][] = [
      ["Input", "42", "<1% of all"],
      ["Cache read", "525k", "87% of all"],
      ["Cache write", "75k", "12% of all"],
      ["Output", "2.5k", "<1% of all"],
      ["Reasoning", "2k", "<1% of all"],
    ];
    for (const [label, n, share] of want) {
      const b = kind(label);
      expect(b).toHaveAttribute("aria-pressed", "true");
      expect(b).toHaveTextContent(`${label}${n}${share}`);
      expect(b).not.toHaveAttribute("aria-disabled", "true");
    }
  });

  it("puts the chart after the totals", () => {
    const { region } = setup();
    const chart = screen.getByRole("region", { name: "Tokens per day" });
    expect(region.compareDocumentPosition(chart) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  it("a click on a kind calls onToggle", () => {
    const { kind, onToggle } = setup();
    fireEvent.click(kind("Cache read"));
    expect(onToggle).toHaveBeenCalledExactlyOnceWith("cacheRead");
  });

  it("with a kind off, the total follows the kinds that are on", () => {
    const { region, kind, onAll } = setup({ kinds: all.filter((k) => k !== "cacheRead") });
    expect(region).toHaveTextContent("of 604.5k tokens · 4 of 5 kinds");
    expect(within(region).getByText("79.5k")).toBeInTheDocument();
    expect(kind("Cache read")).toHaveAttribute("aria-pressed", "false");
    expect(kind("Cache read")).toHaveTextContent("525k");
    fireEvent.click(within(region).getByRole("button", { name: "Show all" }));
    expect(onAll).toHaveBeenCalledOnce();
  });

  it("the last kind on cannot be turned off", () => {
    const { kind, onToggle } = setup({ kinds: ["in"] });
    expect(kind("Input")).toHaveAttribute("aria-disabled", "true");
    expect(kind("Output")).not.toHaveAttribute("aria-disabled", "true");
    fireEvent.click(kind("Input"));
    expect(onToggle).not.toHaveBeenCalled();
  });

  it("Cache read says its share of the prompt", () => {
    const { kind } = setup();
    expect(kind("Cache read")).toHaveTextContent("87% of the prompt");
  });

  it("unknown skill runs: a dash for the prompt share, and a line", () => {
    const { kind, region } = setup({ tokens: tok(100, 5, { cacheRead: 0, cacheWrite: 0, reasoning: 0, unknown: 3 }) });
    expect(kind("Cache read")).toHaveTextContent("— of the prompt");
    expect(region).toHaveTextContent("cache and reasoning unknown for 3 skill runs");
  });

  it.each([
    ["counts the skill runs and leaves out the Tests", 3, 1, "cache and reasoning unknown for 2 skill runs"],
    ["is not there when only Tests are unknown", 2, 2, null],
  ])("the unknown line %s", (_, both, ofTests, want) => {
    const none = { cacheRead: 0, cacheWrite: 0, reasoning: 0 };
    const { region } = setup({ tokens: tok(100, 5, { ...none, unknown: both }), tests: tok(40, 2, { ...none, unknown: ofTests }) });
    const line = within(region).queryByText(/^cache and reasoning unknown/);
    if (want === null) expect(line).toBeNull();
    else expect(line).toHaveTextContent(want);
    expect(within(region).getByText(/^Knowledge base tests: at least 42 of these tokens/)).toBeInTheDocument();
  });

  it("no unknown skill runs: no line", () => {
    const { region } = setup();
    expect(region).not.toHaveTextContent("unknown");
  });

  it("has no style attribute", () => {
    const { container } = setup({ kinds: ["in"] });
    expect(container.querySelector("[style]")).toBeNull();
  });
});
