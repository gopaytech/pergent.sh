import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { UsageDayView } from "../api";
import { fiveParts, tok } from "../test/fixtures";
import { type Kind, KINDS } from "../usageKinds";
import { UsageChart } from "./UsageChart";

const all = KINDS.map((k) => k.key);

// 3 days: all 5 kinds, then input and output only, then nothing.
const days: UsageDayView[] = [
  { day: "2026-12-15", tokens: fiveParts },
  { day: "2026-12-16", tokens: tok(10, 5) },
  { day: "2026-12-17", tokens: tok(0, 0) },
];
const zeros: UsageDayView[] = days.map((d) => ({ ...d, tokens: tok(0, 0) }));

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(new Date("2026-12-17T12:00:00Z"));
});
afterEach(() => vi.useRealTimers());

function setup(daily: UsageDayView[] = days, kinds: Kind[] = all) {
  const view = render(<UsageChart daily={daily} kinds={kinds} />);
  const region = screen.getByRole("region", { name: "Tokens per day" });
  return { region, container: view.container };
}
const parts = (c: HTMLElement, day: string) => [...c.querySelectorAll<SVGRectElement>(`[data-parts="${day}"] rect`)];
const line = () => document.querySelector('[aria-live="polite"]') as HTMLElement;
// markup is the region with its attributes, where a NaN in the geometry would show.
const markup = (el: Element) => new XMLSerializer().serializeToString(el);
const chart = () => screen.getByRole("group", { name: /Tokens per day/ });

describe("UsageChart", () => {
  it("draws one part for each kind with tokens, stacked in the fixed order from the bottom", () => {
    const { container } = setup();
    const first = parts(container, "2026-12-15");
    expect(first.map((r) => r.getAttribute("class"))).toEqual(KINDS.map((k) => k.fill));
    const ys = first.map((r) => Number(r.getAttribute("y")));
    expect([...ys].sort((a, b) => b - a)).toEqual(ys);
    expect(parts(container, "2026-12-16").map((r) => r.getAttribute("class"))).toEqual(["fill-chart-in", "fill-chart-out"]);
    expect(parts(container, "2026-12-17")).toEqual([]);
  });

  it("leaves a kind that is off out, and the others keep their colour", () => {
    const { container } = setup(days, ["in", "cacheWrite", "out", "reasoning"]);
    expect(container.querySelector(".fill-chart-cache-read")).toBeNull();
    expect(parts(container, "2026-12-15").map((r) => r.getAttribute("class"))).toEqual([
      "fill-chart-in",
      "fill-chart-cache-write",
      "fill-chart-out",
      "fill-chart-reasoning",
    ]);
  });

  it("the line above shows the day under the pointer", () => {
    const { container } = setup(days, ["in", "out"]);
    expect(line()).toHaveTextContent("Point at a day to see its numbers.");
    // The whole line is read on each change, so the kind names come with the numbers.
    expect(line()).toHaveAttribute("aria-atomic", "true");
    fireEvent.pointerOver(container.querySelector('[data-day="2026-12-16"]') as Element);
    expect(line()).toHaveTextContent("Wed 16 Dec 2026");
    expect(line()).toHaveTextContent("15 tokens");
    expect(line()).toHaveTextContent("Input 10");
    expect(line()).toHaveTextContent("Output 5");
    expect(line()).not.toHaveTextContent("Cache read");
  });

  it("the arrow keys, Home and End move between the days", () => {
    setup();
    const g = chart();
    expect(g).toHaveAttribute("tabindex", "0");
    fireEvent.keyDown(g, { key: "ArrowLeft" });
    expect(line()).toHaveTextContent("Thu 17 Dec 2026 (today so far)");
    fireEvent.keyDown(g, { key: "ArrowLeft" });
    expect(line()).toHaveTextContent("Wed 16 Dec 2026");
    fireEvent.keyDown(g, { key: "Home" });
    expect(line()).toHaveTextContent("Tue 15 Dec 2026");
    expect(line()).toHaveTextContent("604.5k tokens");
    expect(line()).toHaveTextContent("Cache read 525k");
    fireEvent.keyDown(g, { key: "ArrowLeft" });
    expect(line()).toHaveTextContent("Tue 15 Dec 2026");
    fireEvent.keyDown(g, { key: "ArrowRight" });
    expect(line()).toHaveTextContent("Wed 16 Dec 2026");
    fireEvent.keyDown(g, { key: "End" });
    expect(line()).toHaveTextContent("Thu 17 Dec 2026");
  });

  it("the last day reads today so far only when it is today in UTC", () => {
    const { region } = setup();
    expect(region).toHaveTextContent("today so far");
    cleanup();
    vi.setSystemTime(new Date("2026-12-20T12:00:00Z"));
    const { region: later } = setup([days[0], days[1]]);
    expect(later).not.toHaveTextContent("today so far");
    expect(later).toHaveTextContent("16 Dec");
  });

  it("Show as table lists the days, newest first, with the kinds that are on", () => {
    const { region } = setup(days, ["in", "out"]);
    fireEvent.click(within(region).getByRole("button", { name: "Show as table" }));
    expect(within(region).queryByRole("group", { name: /Tokens per day/ })).toBeNull();
    const rows = within(region).getAllByRole("row");
    expect(rows.map((r) => [...r.children].map((c) => c.textContent))).toEqual([
      ["Day (UTC)", "Input", "Output", "Total"],
      ["17 Dec 2026 (today so far)", "0", "0", "0"],
      ["16 Dec 2026", "10", "5", "15"],
      ["15 Dec 2026", "42", "2.5k", "2.5k"],
    ]);
    fireEvent.click(within(region).getByRole("button", { name: "Show as chart" }));
    expect(chart()).toBeInTheDocument();
  });

  it("all days zero: says so, with no chart and no table button", () => {
    const { region, container } = setup(zeros);
    expect(region).toHaveTextContent("No usage in this period.");
    expect(within(region).queryByRole("button", { name: "Show as table" })).toBeNull();
    expect(container.querySelector("svg")).toBeNull();
    expect(markup(region)).not.toContain("NaN");
  });

  it("usage, but none of the kinds that are on: says so, and keeps the table", () => {
    // 16 Dec has 15 tokens, none of them reasoning.
    const only = setup([days[1], days[2]], ["reasoning"]);
    expect(only.region).toHaveTextContent("No tokens of the kinds that are on in this period.");
    expect(only.region).not.toHaveTextContent("No usage in this period.");
    expect(only.container.querySelector("svg")).toBeNull();
    expect(markup(only.region)).not.toContain("NaN");
    fireEvent.click(within(only.region).getByRole("button", { name: "Show as table" }));
    expect(within(only.region).getAllByRole("row").map((r) => [...r.children].map((c) => c.textContent))).toEqual([
      ["Day (UTC)", "Reasoning", "Total"],
      ["17 Dec 2026 (today so far)", "0", "0"],
      ["16 Dec 2026", "0", "0"],
    ]);
  });

  it("has no style attribute, as a chart or as a table", () => {
    const { region, container } = setup();
    fireEvent.pointerOver(container.querySelector('[data-day="2026-12-15"]') as Element);
    expect(container.querySelector("[style]")).toBeNull();
    expect(markup(region)).not.toContain("NaN");
    fireEvent.click(within(region).getByRole("button", { name: "Show as table" }));
    expect(container.querySelector("[style]")).toBeNull();
  });
});
