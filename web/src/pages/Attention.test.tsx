import { render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { describe, expect, it } from "vitest";

import type { AttentionView } from "../api";
import AttentionRows, { howItClears } from "./Attention";

const row = (kind: string, message: string): AttentionView => ({
  instance: "main",
  project: "acme/payments",
  kind,
  message,
  updatedAt: "2026-11-10T10:00:00Z",
});

function show(items: AttentionView[]) {
  return render(
    <MemoryRouter>
      <AttentionRows items={items} />
    </MemoryRouter>,
  );
}

describe("AttentionRows", () => {
  it("shows a repository whose clones keep failing as Failing, with the engine's message", () => {
    const message =
      "Clones of this repository failed 2 times in the last 7 days. Check the clone token's access and the network to the platform, or the Job memory limit if a clone ran out of memory.";
    show([row("clone_failing", message)]);
    expect(screen.getByText(message)).toBeInTheDocument();
    expect(screen.getByText("Failing")).toHaveClass("pill", "bad");
    expect(screen.getByText("acme/payments")).toBeInTheDocument();
    expect(screen.queryByRole("link")).not.toBeInTheDocument();
  });

  it("shows an out-of-memory repository the same way", () => {
    show([row("out_of_memory", "Reviews ran out of memory 2 times in the last 7 days. Raise the Job memory limit.")]);
    expect(screen.getByText("Failing")).toHaveClass("pill", "bad");
  });

  it("shows a GitLab webhook that is off as Setup, with the engine's message", () => {
    const message =
      "GitLab has switched the webhook off after failed deliveries. Reviews start from the 10-minute check until it is on again. Open the webhook in GitLab and send a test event to turn it on.";
    show([row("webhook_disabled", message)]);
    expect(screen.getByText(message)).toBeInTheDocument();
    expect(screen.getByText("Setup")).toHaveClass("pill", "warn");
  });

  it("shows a kind it does not know as Setup", () => {
    show([row("something_new", "text")]);
    expect(screen.getByText("Setup")).toHaveClass("pill", "warn");
  });
});

describe("howItClears", () => {
  const lines: [string, string][] = [
    ["single_approval", "Checked again every hour, or when the repository is scanned."],
    ["approver_unreachable", "Checked again every hour, or when the repository is scanned."],
    ["no_skill_coverage", "Fix it on the default branch, then scan."],
    ["inputs_over_budget", "Fix it on the default branch, then scan."],
    ["no_project_context", "Fix it on the default branch, then scan."],
    ["skill_missing", "Checked again by the next review."],
    ["no_skills", "Checked again by the next review."],
    ["rules_invalid", "Checked again by the next review."],
    ["out_of_memory", "Goes away when fewer than 2 reviews fail this way in 7 days."],
    ["clone_failing", "Goes away when fewer than 2 reviews fail this way in 7 days."],
  ];
  it.each(lines)("gives %s its line", (kind, line) => {
    expect(howItClears(kind, false)).toBe(line);
  });

  it.each(["token_expiry", "callback_failing", "webhook_disabled", "something_new"])("gives %s no line", (kind) => {
    expect(howItClears(kind, false)).toBeNull();
    expect(howItClears(kind, true)).toBeNull();
  });

  it("tells a viewer who can scan, on the first two lines only", () => {
    expect(howItClears("single_approval", true)).toBe("Checked again every hour, or when the repository is scanned. A maintainer or an admin can scan.");
    expect(howItClears("no_project_context", true)).toBe("Fix it on the default branch, then scan. A maintainer or an admin can scan.");
    expect(howItClears("out_of_memory", true)).toBe("Goes away when fewer than 2 reviews fail this way in 7 days.");
    expect(howItClears("skill_missing", true)).toBe("Checked again by the next review.");
  });
});

describe("AttentionRows how it clears", () => {
  it("shows the line under the message", () => {
    show([row("single_approval", "One approval is enough.")]);
    expect(screen.getByText("One approval is enough.")).toBeInTheDocument();
    expect(screen.getByText("Checked again every hour, or when the repository is scanned.")).toBeInTheDocument();
  });

  it("shows no line for a kind with none", () => {
    show([row("token_expiry", "The token ends soon.")]);
    expect(screen.queryByText(/Checked again|Fix it on|Goes away/)).not.toBeInTheDocument();
  });
});
