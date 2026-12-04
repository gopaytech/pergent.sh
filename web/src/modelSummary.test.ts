import { describe, expect, it } from "vitest";

import type { ChainEntryView, ChainView } from "./api";
import { chainSource, modelNames } from "./modelSummary";

const entry = (name: string) => ({ name }) as ChainEntryView;
const view = (source: ChainView["source"], names: string[] = [], team = "", scope: ChainView["scope"] = "repo"): ChainView => ({
  scope,
  source,
  team,
  readOnly: false,
  savedByAdmin: false,
  entries: names.map(entry),
  choices: [],
});

describe("modelNames", () => {
  it("joins the names in order with an arrow", () => {
    expect(modelNames(view("global", ["a", "b"]))).toBe("a → b");
  });
  it("says No models for an empty list", () => {
    expect(modelNames(view("global"))).toBe("No models");
  });
  it("is empty while loading", () => {
    expect(modelNames(undefined)).toBe("");
  });
});

describe("chainSource", () => {
  it("is set here for the list of the level that shows it", () => {
    expect(chainSource(view("repository"))).toBe("here");
    expect(chainSource(view("team", [], "Payments", "team"))).toBe("here");
    expect(chainSource(view("global", [], "", "global"))).toBe("here");
  });
  it("names the level a list comes from when it is not this one", () => {
    expect(chainSource(view("team", [], "Payments"))).toEqual({ team: "Payments" });
    expect(chainSource(view("global"))).toBe("global");
    expect(chainSource(view("global", [], "", "team"))).toBe("global");
  });
  it("is the review models for a scan list with none of its own", () => {
    expect(chainSource(view("chain"))).toBe("review");
    expect(chainSource(view("chain", [], "", "team"))).toBe("review");
    expect(chainSource(view("chain", [], "", "global"))).toBe("review");
  });
});
