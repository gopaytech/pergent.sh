import { describe, expect, it } from "vitest";

import type { ChainEntryView, ChainView } from "./api";
import { chainSource, modelNames } from "./modelSummary";

const entry = (name: string) => ({ name }) as ChainEntryView;
const view = (source: ChainView["source"], names: string[] = [], team = ""): ChainView => ({
  scope: "repo",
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
  it("names each source", () => {
    expect(chainSource(view("repository"))).toBe("here");
    expect(chainSource(view("team", [], "Payments"))).toEqual({ team: "Payments" });
    expect(chainSource(view("global"))).toBe("global");
    expect(chainSource(view("chain"))).toBe("review");
  });
});
