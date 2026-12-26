import { describe, expect, it } from "vitest";

import { tok } from "../test/fixtures";
import { KINDS } from "../usageKinds";
import { cachedPercent, dash, output, partsText, prompt, reviewsText, skillRunsText, testsText, total } from "./usageParts";

const five = tok(42, 2_500, { cacheRead: 525_000, cacheWrite: 75_000, reasoning: 2_000, unknown: 0 });

describe("usage parts", () => {
  it("reads total, prompt and output from the server's numbers", () => {
    expect([total(five), prompt(five), output(five)]).toEqual([604_542, 600_042, 4_500]);
  });

  it.each([
    ["cache read of the prompt, whole percent", five, "87%"],
    ["no prompt", tok(0, 0), dash],
    ["unknown with no cache and no reasoning", tok(100, 5, { cacheRead: 0, cacheWrite: 0, reasoning: 0, unknown: 3 }), dash],
    ["unknown but some cache read", tok(50, 5, { cacheRead: 50, cacheWrite: 0, reasoning: 0, unknown: 3 }), "50%"],
  ])("cachedPercent: %s", (_name, t, want) => {
    expect(cachedPercent(t)).toBe(want);
  });

  it("writes counts of reviews and skill runs with commas", () => {
    expect(reviewsText(1)).toBe("1 review");
    expect(reviewsText(7_282)).toBe("7,282 reviews");
    expect(skillRunsText(1)).toBe("1 skill run");
    expect(skillRunsText(1_200)).toBe("1,200 skill runs");
  });

  it("partsText names all 5 parts, and the unknown skill runs", () => {
    expect(partsText(five)).toBe("input 42 · cache read 525k · cache write 75k · output 2.5k · reasoning 2k");
    expect(partsText(tok(100, 5, { cacheRead: 0, cacheWrite: 0, reasoning: 0, unknown: 1 }))).toBe(
      "input 100 · cache read 0 · cache write 0 · output 5 · reasoning 0 · unknown for 1 skill run",
    );
  });

  const all = KINDS.map((k) => k.key);
  const unknown = (n: number) => ({ cacheRead: 0, cacheWrite: 0, reasoning: 0, unknown: n });
  it.each([
    ["is empty with no Test", tok(0, 0), all, ""],
    ["says that the tokens are a part of the total", tok(12_000, 345), all, "Knowledge base tests: 12.3k of these tokens"],
    ["counts the kinds that are on, as the total does", tok(12_000, 345), ["out" as const], "Knowledge base tests: 345 of these tokens"],
    ["says that the number is too low, for 1 Test", tok(12_000, 345, unknown(1)), all, "Knowledge base tests: at least 12.3k of these tokens · some usage unknown for 1 test"],
    ["says that the number is too low, for 2 Tests", tok(12_000, 345, unknown(2)), all, "Knowledge base tests: at least 12.3k of these tokens · some usage unknown for 2 tests"],
    ["shows no 0 when nothing is known", tok(0, 0, unknown(1)), all, "Knowledge base tests: unknown for 1 test"],
  ])("testsText %s", (_, tests, kinds, want) => {
    expect(testsText(tests, kinds)).toBe(want);
  });
});
