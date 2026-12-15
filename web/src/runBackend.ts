import type { RunBackend } from "./api";

// What the Run on select of a repository and of an API client share. stored
// is what the server holds, shown is what the select shows now (the person's
// pick, else stored), available is the admin's Substrate switch.
export function runOnState(stored: RunBackend, shown: RunBackend, available: boolean) {
  return {
    // Not offered at all while the switch is off, unless Substrate is stored
    // or picked: then the person must see it.
    show: available || stored === "substrate" || shown === "substrate",
    // With the switch off the select holds still, except while the person has
    // a pick that differs from what is stored: that pick can be undone.
    disabled: !available && shown === stored,
    // The server refuses Substrate while the switch is off, unless it is
    // stored already.
    substrateLabel: available ? "Substrate" : "Substrate (turned off by an admin)",
    substrateDisabled: !available && stored !== "substrate",
  };
}
