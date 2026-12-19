import { describe, expect, it } from "vitest";
import { count } from "./ui";
import { fiveParts } from "./test/fixtures";
import { KINDS, kindsParam, parseKinds, shareText, sumKinds } from "./usageKinds";

describe("token kinds", () => {
  it("lists the 5 kinds in the fixed order", () => {
    expect(KINDS.map((k) => k.key)).toEqual(["in", "cacheRead", "cacheWrite", "out", "reasoning"]);
    expect(KINDS.map((k) => k.label)).toEqual(["Input", "Cache read", "Cache write", "Output", "Reasoning"]);
    expect(KINDS[0].fill).toBe("fill-chart-in");
    expect(KINDS[0].dot).toBe("bg-chart-in");
  });

  it("sums the kinds that are on", () => {
    // total is the plain sum of the 5 kinds: unknown only counts rows, not tokens.
    expect(sumKinds(fiveParts, ["in", "cacheRead", "cacheWrite", "out", "reasoning"])).toBe(fiveParts.total);
    expect(sumKinds(fiveParts, ["in", "out"])).toBe(2_542);
    expect(sumKinds(fiveParts, [])).toBe(0);
  });

  it("writes a share as text", () => {
    expect(shareText(0, 100)).toBe("0%");
    expect(shareText(1, 1000)).toBe("<1%");
    expect(shareText(86, 100)).toBe("86%");
    expect(shareText(999, 1000)).toBe(">99%");
    expect(shareText(1000, 1000)).toBe("100%");
    expect(shareText(0, 0)).toBe("—");
  });

  it("reads and writes the kinds in the address", () => {
    expect(parseKinds(null)).toHaveLength(5);
    expect(parseKinds("out,in")).toEqual(["in", "out"]);
    expect(parseKinds("in,nope")).toEqual(["in"]);
    expect(parseKinds("nope")).toHaveLength(5);
    expect(kindsParam(["in", "out"])).toBe("in,out");
    expect(kindsParam(parseKinds(null))).toBeNull();
  });

  it("writes billions as B", () => {
    expect(count(999_900_000)).toBe("999.9M");
    expect(count(1_000_000_000)).toBe("1B");
    expect(count(2_500_000_000)).toBe("2.5B");
    expect(count(48_200)).toBe("48.2k");
  });

  it("rolls a count that rounds up to 1000k into M, and 1000M into B", () => {
    expect(count(999_949)).toBe("999.9k");
    expect(count(999_950)).toBe("1M");
    expect(count(999_999_999)).toBe("1B");
  });
});
