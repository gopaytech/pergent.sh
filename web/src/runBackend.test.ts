import { describe, expect, it } from "vitest";

import { runOnState } from "./runBackend";

describe("runOnState", () => {
  it.each([
    // stored, shown, available, show, disabled, substrateDisabled, label
    ["kubernetes", "kubernetes", true, true, false, false, "Substrate"],
    ["kubernetes", "kubernetes", false, false, true, true, "Substrate (turned off by an admin)"],
    ["substrate", "substrate", false, true, true, false, "Substrate (turned off by an admin)"],
    ["substrate", "kubernetes", false, true, false, false, "Substrate (turned off by an admin)"],
    // An unsaved Substrate pick after the switch went off can be undone, but is not offered again.
    ["kubernetes", "substrate", false, true, false, true, "Substrate (turned off by an admin)"],
    ["substrate", "substrate", true, true, false, false, "Substrate"],
  ] as const)("stored %s, shown %s, available %s", (stored, shown, available, show, disabled, substrateDisabled, label) => {
    expect(runOnState(stored, shown, available)).toEqual({ show, disabled, substrateDisabled, substrateLabel: label });
  });
});
