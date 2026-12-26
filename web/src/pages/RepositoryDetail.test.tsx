import { cleanup, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { RepoActionsView, RepositoryDetailView, Role } from "../api";
import { fakeApi } from "../test/fakeApi";
import {
  chainRepoInherit,
  reviewersNone,
  librarySkills,
  linkable,
  pastDismissals,
  repoDetail,
  repoGadgets,
  repoKnowledge,
  repoPayments,
  repoTeams,
  repoToolsPaused,
  repoWidgets,
  reviewBlocking,
  skillResults,
  skillTokens,
  ssoAdmin,
  viewer,
  securitySettings,
} from "../test/fixtures";
import { renderApp } from "../test/render";

afterEach(() => vi.unstubAllGlobals());

// removeButton is the card's Remove repository action: the card's fold
// button in the title has the same name.
const removeButton = (card: HTMLElement) =>
  within(card)
    .getAllByRole("button", { name: "Remove repository" })
    .find((b) => !b.hasAttribute("data-fold")) as HTMLElement;


const payments = repoDetail(repoPayments);
const widgets = repoDetail(repoWidgets);

const noInputs = { branch: "main", skills: [], detected: [], instructions: "" };

const base = {
  "GET /api/me": { body: ssoAdmin },
  "GET /api/repositories/main/acme/payments": { body: payments },
  "GET /api/repositories/main/acme/widgets": { body: widgets },
  "GET /api/skills": { body: librarySkills },
  "GET /api/repositories/main/acme/payments/inputs": { body: noInputs },
  "GET /api/repositories/main/acme/widgets/inputs": { body: noInputs },
  "GET /api/repositories/main/acme/payments/teams": { body: repoTeams },
  "GET /api/repositories/main/acme/widgets/teams": { body: repoTeams },
  "GET /api/repositories/main/acme/payments/chain": { body: chainRepoInherit },
  "GET /api/repositories/main/acme/widgets/chain": { body: chainRepoInherit },
  "GET /api/repositories/main/acme/payments/reviewers": { body: reviewersNone },
  "GET /api/repositories/main/acme/widgets/reviewers": { body: reviewersNone },
  "GET /api/repositories/main/acme/payments/knowledge": { body: repoKnowledge },
  "GET /api/repositories/main/acme/widgets/knowledge": { body: repoKnowledge },
  "GET /api/repositories/main/acme/payments/skill-results/tokens": { body: [] },
  "GET /api/repositories/main/acme/payments/security/settings": { body: securitySettings },
  "GET /api/repositories/main/acme/payments/security/chain": { body: { ...chainRepoInherit, source: "chain", team: "" } },
  "GET /api/reviews?project=acme%2Fpayments&days=90": { body: { items: [reviewBlocking], nextCursor: "" } },
};

describe("RepositoryDetail: the multi review line", () => {
  const withMulti = (multiReview: { on: boolean; reviewers: number; judge: string }) => ({
    ...base,
    "GET /api/repositories/main/acme/payments": { body: { ...payments, multiReview } },
  });

  it("names the count of reviewers and the judge while multi review is on", async () => {
    renderAt("/repos/main/acme/payments", withMulti({ on: true, reviewers: 3, judge: "Claude Opus" }));
    expect(await screen.findByText("Multi review: on (3 reviewers, judge Claude Opus)")).toBeInTheDocument();
  });

  it("says when multi review is on with no judge", async () => {
    renderAt("/repos/main/acme/payments", withMulti({ on: true, reviewers: 3, judge: "" }));
    expect(await screen.findByText("Multi review: on (3 reviewers, no judge)")).toBeInTheDocument();
  });

  it("says multi review is off, and has no panel line", async () => {
    renderAt("/repos/main/acme/payments", withMulti({ on: false, reviewers: 1, judge: "" }));
    expect(await screen.findByText("Multi review: off")).toBeInTheDocument();
    expect(screen.queryByText(/^Panel:/)).not.toBeInTheDocument();
  });
});

describe("RepositoryDetail: the owner team line", () => {
  const withOwner = (ownerTeam: { id: number; name: string; open: boolean; viaInstance: boolean } | null) => ({
    ...base,
    "GET /api/repositories/main/acme/payments": { body: { ...payments, ownerTeam } },
  });

  it("links the owner team to its page when the session may open it", async () => {
    renderAt("/repos/main/acme/payments", withOwner({ id: 2, name: "Payments", open: true, viaInstance: false }));
    const link = await screen.findByRole("link", { name: "Payments" });
    expect(link).toHaveAttribute("href", "/teams/2");
    expect(link.closest(".sub")).toHaveTextContent("Owner team: Payments");
  });

  it("shows the owner team as plain text when the session may not open it", async () => {
    renderAt("/repos/main/acme/payments", withOwner({ id: 2, name: "Payments", open: false, viaInstance: false }));
    expect(await screen.findByText("Owner team: Payments")).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Payments" })).not.toBeInTheDocument();
  });

  it("has no owner team line when there is none", async () => {
    renderAt("/repos/main/acme/payments", withOwner(null));
    await screen.findByText("Multi review: off");
    expect(screen.queryByText(/Owner team/)).not.toBeInTheDocument();
  });
});

describe("RepositoryDetail: the header links", () => {
  // header is the page's header, where the links are.
  const header = async () => (await screen.findByRole("heading", { level: 1, name: "acme/payments" })).closest(".top") as HTMLElement;
  const as = (role: Role, body: Partial<RepositoryDetailView> = {}) => ({
    ...base,
    "GET /api/me": { body: role === "admin" ? ssoAdmin : viewer },
    "GET /api/repositories/main/acme/payments": { body: { ...repoDetail(repoPayments, role), ...body } },
  });

  it("links an admin to the repository's usage", async () => {
    renderAt("/repos/main/acme/payments", as("admin"));
    expect(within(await header()).getByRole("link", { name: "Usage" })).toHaveAttribute("href", "/admin/usage/main/acme/payments");
  });

  it.each(["maintainer", "viewer"] as const)("has no usage link for a %s, who cannot open that page", async (role) => {
    renderAt("/repos/main/acme/payments", as(role));
    expect(within(await header()).queryByRole("link", { name: "Usage" })).toBeNull();
  });

  it.each(["admin", "maintainer", "viewer"] as const)("links to the repository on GitLab for the role %s", async (role) => {
    renderAt("/repos/main/acme/payments", as(role));
    expect(within(await header()).getByRole("link", { name: "Open in GitLab ↗" })).toHaveAttribute("href", "https://gitlab.example.com/acme/payments");
  });

  it("has no GitLab link when the address is unknown or not http(s)", async () => {
    for (const webURL of ["", "javascript:alert(1)"]) {
      const { unmount } = renderAt("/repos/main/acme/payments", as("admin", { webURL }));
      const top = await header();
      expect(within(top).getByRole("link", { name: "Usage" })).toBeInTheDocument();
      expect(within(top).queryByRole("link", { name: /Open in/ })).toBeNull();
      unmount();
    }
  });
});

describe("RepositoryDetail: the merge gate line", () => {
  const withBlocking = (value: string) => {
    const detail = repoDetail(repoPayments, "viewer");
    detail.settings.blockingStatus = { value, overridden: value === "neutral" };
    return { ...base, "GET /api/me": { body: viewer }, "GET /api/repositories/main/acme/payments": { body: detail } };
  };

  it("says the merge gate is off while the blocking status is neutral, also to a viewer", async () => {
    renderAt("/repos/main/acme/payments", withBlocking("neutral"));
    expect(await screen.findByText("Merge gate: off (blocking status is neutral)")).toBeInTheDocument();
  });

  it("has no merge gate line while the blocking status is failed", async () => {
    renderAt("/repos/main/acme/payments", withBlocking("failed"));
    await screen.findByText("Multi review: off");
    expect(screen.queryByText(/^Merge gate/)).not.toBeInTheDocument();
  });
});

describe("RepositoryDetail", () => {
  it("shows the repository's reviews first", async () => {
    renderAt("/repos/main/acme/payments", base);
    expect(await screen.findByRole("heading", { name: "acme/payments" })).toBeInTheDocument();
    expect(screen.getByText((_, el) => el?.classList.contains("sub") === true && /GitLab · main · switched on in the dashboard/.test(el.textContent ?? ""))).toBeInTheDocument();
    const tabs = screen.getByRole("tablist");
    for (const name of ["Reviews", "Settings", "Skills & instructions", "Setup (1)"]) {
      expect(within(tabs).getByRole("tab", { name })).toBeInTheDocument();
    }
    expect(within(tabs).getByRole("tab", { name: "Reviews" })).toHaveAttribute("aria-selected", "true");
    // The page names the repository and its platform, so a row shows only the change number.
    const link = await screen.findByRole("link", { name: /^!77 · / });
    expect(link).toHaveAttribute("href", "/reviews/main/acme/payments/77");
    const list = screen.getByRole("region", { name: "Reviews of this repository" });
    expect(list).not.toHaveTextContent("acme/payments !77");
    expect(within(list).queryByText("GitLab")).not.toBeInTheDocument();
  });

  it("shows Settings to a maintainer of the repository, whoever they are elsewhere", async () => {
    renderAt("/repos/main/acme/payments", {
      ...base,
      "GET /api/me": { body: viewer },
      "GET /api/repositories/main/acme/payments": { body: repoDetail(repoPayments, "maintainer") },
    });
    expect(await screen.findByRole("tab", { name: "Settings" })).toBeInTheDocument();
  });

  it("hides Settings from a viewer of the repository, even an admin elsewhere", async () => {
    renderAt("/repos/main/acme/payments?tab=settings", {
      ...base,
      "GET /api/me": { body: ssoAdmin },
      "GET /api/repositories/main/acme/payments": { body: repoDetail(repoPayments, "viewer") },
    });
    await screen.findByRole("heading", { name: "acme/payments" });
    expect(screen.queryByRole("tab", { name: "Settings" })).not.toBeInTheDocument();
    // ?tab=settings falls back to Reviews.
    expect(screen.getByRole("tab", { name: "Reviews" })).toHaveAttribute("aria-selected", "true");
    expect(screen.queryByRole("switch")).not.toBeInTheDocument();
  });

  it("shows custom on a setting set here, and no badge on one from the global settings", async () => {
    renderAt("/repos/main/acme/payments?tab=settings", base);
    const approve = (await screen.findByRole("switch", { name: "Approve clean reviews" })).closest(".set") as HTMLElement;
    expect(within(approve).getByText("custom")).toHaveClass("badge");
    expect(within(approve).getByRole("switch")).toBeChecked();
    const drafts = screen.getByRole("switch", { name: "Review drafts" }).closest(".set") as HTMLElement;
    expect(drafts.querySelector(".badge")).toBeNull();
    expect(screen.getByRole("combobox", { name: "Status when a review can't run" })).toHaveValue("failed");
    expect(screen.getByRole("textbox", { name: "Timeout (seconds)" })).toHaveValue("600");
    const memory = screen.getByRole("textbox", { name: "Memory limit" });
    expect(memory).toHaveValue("6Gi");
    expect(within(memory.closest(".set") as HTMLElement).getByText("custom")).toBeInTheDocument();
    // skills null: the default list, no switches to choose with.
    expect(await screen.findByRole("radio", { name: "Use the global skills (code-review)" })).toBeChecked();
    expect(screen.getByRole("radio", { name: "Choose skills" })).not.toBeChecked();
    expect(screen.queryByRole("switch", { name: "Skill code-review" })).not.toBeInTheDocument();
    expect(screen.queryByText("config file")).not.toBeInTheDocument();
  });

  it("disables a config-managed repository's settings", async () => {
    const fake = fakeApi(base);
    renderApp("/repos/main/acme/widgets?tab=settings", { unfolded: true });
    expect(await screen.findAllByText("config file")).not.toHaveLength(0);
    // A config repository can't choose, but its skills are shown.
    await screen.findByRole("switch", { name: "Skill code-review" });
    for (const el of [
      screen.getByRole("switch", { name: "Approve clean reviews" }),
      screen.getByRole("switch", { name: "Review drafts" }),
      screen.getByRole("combobox", { name: "Status when a review can't run" }),
      screen.getByRole("combobox", { name: "Status when a review finds blocking issues" }),
      screen.getByRole("textbox", { name: "Timeout (seconds)" }),
      screen.getByRole("textbox", { name: "Max steps" }),
      screen.getByRole("textbox", { name: "Memory limit" }),
      screen.getByRole("switch", { name: "Skill code-review" }),
      screen.getByRole("radio", { name: "Choose skills" }),
      screen.getByRole("radio", { name: /Use the global skills/ }),
    ]) {
      expect(el).toBeDisabled();
    }
    expect(screen.queryByRole("button", { name: "Save" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Clear all settings" })).not.toBeInTheDocument();
    expect(fake.calls.filter((c) => c.method !== "GET")).toHaveLength(0);
  });

  it("saves only what changed, with the CSRF token", async () => {
    const saved = {
      ...payments,
      settings: {
        ...payments.settings,
        approve: { value: false, overridden: true },
        jobTimeoutSeconds: { value: 900, overridden: true },
        skills: { value: ["code-review", "security-review"], overridden: true },
      },
    };
    const fake = fakeApi({ ...base, "PUT /api/repositories/main/acme/payments/settings": { body: saved } });
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    await userEvent.click(await screen.findByRole("switch", { name: "Approve clean reviews" }));
    const timeout = screen.getByRole("textbox", { name: "Timeout (seconds)" });
    await userEvent.clear(timeout);
    await userEvent.type(timeout, "900");
    await userEvent.click(await screen.findByRole("radio", { name: "Choose skills" }));
    await userEvent.click(await screen.findByRole("switch", { name: "Skill security-review" }));
    await userEvent.click(screen.getByRole("button", { name: "Save" }));

    const [put] = fake.find("PUT", "/api/repositories/main/acme/payments/settings");
    expect(put.headers.get("X-CSRF-Token")).toBe("csrf-123");
    expect(put.body).toEqual({ approve: false, jobTimeoutSeconds: 900, skills: ["code-review", "security-review"] });
    expect(await screen.findByText("Saved.")).toBeInTheDocument();
    const timeoutRow = screen.getByRole("textbox", { name: "Timeout (seconds)" }).closest(".set") as HTMLElement;
    expect(within(timeoutRow).getByText("custom")).toBeInTheDocument();
  });

  it("shows Max steps with its help text and whether it is overridden", async () => {
    fakeApi(base);
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    const steps = await screen.findByRole("textbox", { name: "Max steps" });
    expect(steps).toHaveValue("40");
    const row = steps.closest(".set") as HTMLElement;
    expect(row.querySelector(".badge")).toBeNull();
    expect(
      within(row).getByText("Steps each review run may take before pergent stops it; each step can call several tools. Empty: the global value."),
    ).toBeInTheDocument();
  });

  it("saves a changed Max steps and shows it overridden", async () => {
    const saved = { ...payments, settings: { ...payments.settings, maxTurns: { value: 120, overridden: true } } };
    const fake = fakeApi({ ...base, "PUT /api/repositories/main/acme/payments/settings": { body: saved } });
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    const steps = await screen.findByRole("textbox", { name: "Max steps" });
    await userEvent.clear(steps);
    await userEvent.type(steps, "120");
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(fake.find("PUT", "/api/repositories/main/acme/payments/settings")[0].body).toEqual({ maxTurns: 120 });
    expect(await screen.findByText("Saved.")).toBeInTheDocument();
    const row = screen.getByRole("textbox", { name: "Max steps" }).closest(".set") as HTMLElement;
    expect(within(row).getByText("custom")).toBeInTheDocument();
  });

  it("sends an emptied Max steps as null, the default", async () => {
    const fake = fakeApi({ ...base, "PUT /api/repositories/main/acme/payments/settings": { body: payments } });
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    await userEvent.clear(await screen.findByRole("textbox", { name: "Max steps" }));
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(fake.find("PUT", "/api/repositories/main/acme/payments/settings")[0].body).toEqual({ maxTurns: null });
  });

  it.each(["4", "201", "abc", "40.5"])("refuses Max steps %s without asking the server", async (text) => {
    const fake = fakeApi(base);
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    const steps = await screen.findByRole("textbox", { name: "Max steps" });
    await userEvent.clear(steps);
    await userEvent.type(steps, text);
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByText("Max steps is a whole number from 5 to 200.")).toBeInTheDocument();
    expect(fake.calls.filter((c) => c.method === "PUT")).toHaveLength(0);
  });

  const timeoutProblem = "The timeout is a whole number of seconds, from 60 to 7200.";

  it.each(["abc", "59", "7201", "90.5"])("refuses Timeout %s without asking the server", async (text) => {
    const fake = fakeApi(base);
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    const timeout = await screen.findByRole("textbox", { name: "Timeout (seconds)" });
    await userEvent.clear(timeout);
    await userEvent.type(timeout, text);
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByText(timeoutProblem)).toBeInTheDocument();
    expect(fake.calls.filter((c) => c.method === "PUT")).toHaveLength(0);
  });

  it("sends an emptied Timeout as null, the default", async () => {
    const fake = fakeApi({ ...base, "PUT /api/repositories/main/acme/payments/settings": { body: payments } });
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    await userEvent.clear(await screen.findByRole("textbox", { name: "Timeout (seconds)" }));
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(fake.find("PUT", "/api/repositories/main/acme/payments/settings")[0].body).toEqual({ jobTimeoutSeconds: null });
  });

  it("shows the re-run caps, editable by an admin of the repository", async () => {
    fakeApi(base);
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    const perMR = await screen.findByRole("spinbutton", { name: "Re-run cap per MR/PR (per day)" });
    const perRepo = screen.getByRole("spinbutton", { name: "Re-run cap per repository (per day)" });
    expect(perMR).toHaveValue(10);
    expect(perRepo).toHaveValue(50);
    expect((perMR.closest(".set") as HTMLElement).querySelector(".badge")).toBeNull();
    expect(perMR).not.toHaveAttribute("readonly");
    expect(perMR).toBeEnabled();
    expect(perRepo).not.toHaveAttribute("readonly");
    expect(screen.queryByText(/Only admins of this repository change its re-run caps/)).not.toBeInTheDocument();
  });

  it("saves a changed re-run cap and leaves the other alone", async () => {
    const saved = {
      ...payments,
      settings: { ...payments.settings, rerunLimitPerRepo: { value: 200, overridden: true } },
    };
    const fake = fakeApi({ ...base, "PUT /api/repositories/main/acme/payments/settings": { body: saved } });
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    const perRepo = await screen.findByRole("spinbutton", { name: "Re-run cap per repository (per day)" });
    await userEvent.clear(perRepo);
    await userEvent.type(perRepo, "200");
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    const [put] = fake.find("PUT", "/api/repositories/main/acme/payments/settings");
    expect(put.headers.get("X-CSRF-Token")).toBe("csrf-123");
    expect(put.body).toEqual({ rerunLimitPerRepo: 200 });
    expect(await screen.findByText("Saved.")).toBeInTheDocument();
    const row = screen.getByRole("spinbutton", { name: "Re-run cap per repository (per day)" }).closest(".set") as HTMLElement;
    expect(within(row).getByText("custom")).toBeInTheDocument();
    expect(screen.getByRole("spinbutton", { name: "Re-run cap per repository (per day)" })).toHaveValue(200);
  });

  it("sends an emptied re-run cap as null, the default", async () => {
    const fake = fakeApi({ ...base, "PUT /api/repositories/main/acme/payments/settings": { body: payments } });
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    await userEvent.clear(await screen.findByRole("spinbutton", { name: "Re-run cap per MR/PR (per day)" }));
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(fake.find("PUT", "/api/repositories/main/acme/payments/settings")[0].body).toEqual({ rerunLimitPerMR: null });
  });

  it.each(["0", "1001", "2.5"])("refuses the re-run cap %s without asking the server", async (value) => {
    const fake = fakeApi(base);
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    const perMR = await screen.findByRole("spinbutton", { name: "Re-run cap per MR/PR (per day)" });
    await userEvent.clear(perMR);
    await userEvent.type(perMR, value);
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(screen.getByText("The re-run caps are whole numbers from 1 to 1000.")).toBeInTheDocument();
    expect(fake.calls.filter((c) => c.method === "PUT")).toHaveLength(0);
  });

  it("shows Inline findings after Review drafts and sends only that key when it is switched off", async () => {
    const fake = fakeApi({
      ...base,
      "PUT /api/repositories/main/acme/payments/settings": { body: payments },
    });
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    const toggle = await screen.findByRole("switch", { name: "Inline findings" });
    expect(toggle).toBeChecked();
    expect(
      screen.getByText(
        "Post each finding as a comment on its lines, with a one-click fix when it is small. Off keeps every finding in the review comment.",
      ),
    ).toBeInTheDocument();
    const switches = screen.getAllByRole("switch").map((el) => el.getAttribute("aria-label") ?? el.textContent);
    expect(switches.indexOf("Inline findings")).toBe(switches.indexOf("Review drafts") + 1);
    await userEvent.click(toggle);
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(fake.find("PUT", "/api/repositories/main/acme/payments/settings")[0].body).toEqual({ inlineFindings: false });
  });

  it("shows the commands switch after Inline findings and sends only that key when it is switched off", async () => {
    const fake = fakeApi({
      ...base,
      "PUT /api/repositories/main/acme/payments/settings": { body: payments },
    });
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    const toggle = await screen.findByRole("switch", { name: "Only the author and maintainers use commands" });
    expect(toggle).toBeChecked();
    expect(
      screen.getByText(
        "When on, only the author of a change and the repository's maintainers and owners can use pergent commands on it. When off, anyone with write access can.",
      ),
    ).toBeInTheDocument();
    const switches = screen.getAllByRole("switch").map((el) => el.getAttribute("aria-label") ?? el.textContent);
    expect(switches.indexOf("Only the author and maintainers use commands")).toBe(switches.indexOf("Inline findings") + 1);
    await userEvent.click(toggle);
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(fake.find("PUT", "/api/repositories/main/acme/payments/settings")[0].body).toEqual({
      commandsAuthorAndMaintainersOnly: false,
    });
  });

  it("shows the incremental reviews switch after the commands switch and sends only that key when it is switched off", async () => {
    const fake = fakeApi({
      ...base,
      "PUT /api/repositories/main/acme/payments/settings": { body: payments },
    });
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    const toggle = await screen.findByRole("switch", { name: "Incremental reviews" });
    expect(toggle).toBeChecked();
    expect(screen.getByText("After a push, review only the files changed since the last review.")).toBeInTheDocument();
    const switches = screen.getAllByRole("switch").map((el) => el.getAttribute("aria-label") ?? el.textContent);
    expect(switches.indexOf("Incremental reviews")).toBe(switches.indexOf("Only the author and maintainers use commands") + 1);
    await userEvent.click(toggle);
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(fake.find("PUT", "/api/repositories/main/acme/payments/settings")[0].body).toEqual({
      incrementalReviews: false,
    });
  });

  it("shows the learn from dismissals switch after the incremental reviews switch and sends only that key when it is switched off", async () => {
    const fake = fakeApi({
      ...base,
      "PUT /api/repositories/main/acme/payments/settings": { body: payments },
    });
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    const toggle = await screen.findByRole("switch", { name: "Learn from dismissals" });
    expect(toggle).toBeChecked();
    expect(screen.getByText("Later reviews are told what people with write access rejected, and why.")).toBeInTheDocument();
    const switches = screen.getAllByRole("switch").map((el) => el.getAttribute("aria-label") ?? el.textContent);
    expect(switches.indexOf("Learn from dismissals")).toBe(switches.indexOf("Incremental reviews") + 1);
    await userEvent.click(toggle);
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(fake.find("PUT", "/api/repositories/main/acme/payments/settings")[0].body).toEqual({
      learnFromDismissals: false,
    });
  });

  it("shows the quiet reviews switch after the learn from dismissals switch and sends only that key when it is switched on", async () => {
    const fake = fakeApi({
      ...base,
      "PUT /api/repositories/main/acme/payments/settings": { body: payments },
    });
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    const toggle = await screen.findByRole("switch", { name: "Quiet reviews" });
    expect(toggle).not.toBeChecked();
    expect(
      screen.getByText("Fewer nitpicks, no suggestion threads and a shorter comment. Blocking findings, failures and approval stay the same."),
    ).toBeInTheDocument();
    const switches = screen.getAllByRole("switch").map((el) => el.getAttribute("aria-label") ?? el.textContent);
    expect(switches.indexOf("Quiet reviews")).toBe(switches.indexOf("Learn from dismissals") + 1);
    await userEvent.click(toggle);
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(fake.find("PUT", "/api/repositories/main/acme/payments/settings")[0].body).toEqual({
      quietReviews: true,
    });
  });

  it("shows the comment layout and sends only that key, as the list in its new order", async () => {
    const fake = fakeApi({
      ...base,
      "PUT /api/repositories/main/acme/payments/settings": { body: payments },
    });
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    const section = await screen.findByRole("region", { name: "Comment layout" });
    expect(within(section).getAllByRole("listitem").map((r) => within(r).getByRole("combobox").getAttribute("aria-label"))).toEqual([
      "Summary state",
      "Findings state",
      "Dismissed state",
      "Checks state",
      "Files state",
    ]);
    await userEvent.click(within(section).getByRole("button", { name: "Move Checks up" }));
    await userEvent.selectOptions(within(section).getByRole("combobox", { name: "Findings state" }), "open");
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(fake.find("PUT", "/api/repositories/main/acme/payments/settings")[0].body).toEqual({
      commentLayout: ["summary:open", "findings:open", "checks:open", "dismissed:collapsed", "files:collapsed"],
    });
  });

  it("does not pin a repository that follows the default when a row is moved and moved back", async () => {
    const fake = fakeApi({
      ...base,
      "PUT /api/repositories/main/acme/payments/settings": { body: payments },
    });
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    const section = await screen.findByRole("region", { name: "Comment layout" });
    await userEvent.click(within(section).getByRole("button", { name: "Move Files up" }));
    await userEvent.click(within(section).getByRole("button", { name: "Move Files down" }));
    // Something else changed, so a save is sent; the layout is not in it.
    await userEvent.click(screen.getByRole("switch", { name: "Quiet reviews" }));
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(fake.find("PUT", "/api/repositories/main/acme/payments/settings")[0].body).toEqual({ quietReviews: true });
  });

  it("sends null for the layout once Use the built-in layout is pressed on a repository that sets one", async () => {
    const own = repoDetail(repoPayments);
    own.settings.commentLayout = { value: ["findings:open", "files:open"], overridden: true };
    const fake = fakeApi({
      ...base,
      "GET /api/repositories/main/acme/payments": { body: own },
      "PUT /api/repositories/main/acme/payments/settings": { body: payments },
    });
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    const section = await screen.findByRole("region", { name: "Comment layout" });
    expect(within(section).getAllByRole("listitem")).toHaveLength(5);
    await userEvent.click(within(section).getByRole("button", { name: "Use the built-in layout" }));
    expect(within(section).getByText(/Will follow the default layout once you save/)).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(fake.find("PUT", "/api/repositories/main/acme/payments/settings")[0].body).toEqual({ commentLayout: null });
  });

  it("shows a maintainer the re-run caps read-only and never sends them", async () => {
    const asMaintainer = repoDetail(repoPayments, "maintainer");
    const fake = fakeApi({
      ...base,
      "GET /api/repositories/main/acme/payments": { body: asMaintainer },
      "PUT /api/repositories/main/acme/payments/settings": { body: asMaintainer },
    });
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    const perMR = await screen.findByRole("spinbutton", { name: "Re-run cap per MR/PR (per day)" });
    const perRepo = screen.getByRole("spinbutton", { name: "Re-run cap per repository (per day)" });
    expect(perMR).toHaveAttribute("readonly");
    expect(perRepo).toHaveAttribute("readonly");
    expect(perMR).toHaveValue(10);
    expect(screen.getByText("Only admins of this repository change its re-run caps.")).toBeInTheDocument();
    // Typing does nothing to a read-only input.
    await userEvent.type(perMR, "5");
    expect(perMR).toHaveValue(10);
    await userEvent.click(screen.getByRole("switch", { name: "Review drafts" }));
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(fake.find("PUT", "/api/repositories/main/acme/payments/settings")[0].body).toEqual({ reviewDrafts: true });
  });

  it("says in the reset confirmation that a maintainer's reset leaves the re-run caps", async () => {
    const asMaintainer = repoDetail(repoPayments, "maintainer");
    fakeApi({ ...base, "GET /api/repositories/main/acme/payments": { body: asMaintainer } });
    const confirm = vi.spyOn(window, "confirm").mockReturnValue(false);
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    await userEvent.click(await screen.findByRole("button", { name: "Clear all settings" }));
    expect(confirm).toHaveBeenCalledWith(expect.stringContaining("The re-run caps stay as they are"));
    confirm.mockRestore();
  });

  it("doesn't say so to an admin, whose reset covers the caps", async () => {
    fakeApi(base);
    const confirm = vi.spyOn(window, "confirm").mockReturnValue(false);
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    await userEvent.click(await screen.findByRole("button", { name: "Clear all settings" }));
    expect(confirm).toHaveBeenCalledWith("Put every setting of this repository back to the global value? The review models and the security scan models stay as they are.");
    confirm.mockRestore();
  });

  it("disables the re-run caps of a config-managed repository", async () => {
    fakeApi(base);
    renderApp("/repos/main/acme/widgets?tab=settings", { unfolded: true });
    await screen.findAllByText("config file");
    expect(screen.getByRole("spinbutton", { name: "Re-run cap per MR/PR (per day)" })).toBeDisabled();
    expect(screen.getByRole("spinbutton", { name: "Re-run cap per repository (per day)" })).toBeDisabled();
  });

  it("shows the server's error when a value is refused", async () => {
    fakeApi({
      ...base,
      "PUT /api/repositories/main/acme/payments/settings": { status: 400, body: { error: "jobMemory must be at least 256Mi" } },
    });
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    const memory = await screen.findByRole("textbox", { name: "Memory limit" });
    await userEvent.clear(memory);
    await userEvent.type(memory, "1Mi");
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("jobMemory must be at least 256Mi");
  });

  it("resets every setting to its default", async () => {
    vi.stubGlobal("confirm", vi.fn(() => true));
    const fake = fakeApi({
      ...base,
      "POST /api/repositories/main/acme/payments/settings/reset": { body: payments },
    });
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    await userEvent.click(await screen.findByRole("button", { name: "Clear all settings" }));
    const [post] = fake.find("POST", "/api/repositories/main/acme/payments/settings/reset");
    expect(post.headers.get("X-CSRF-Token")).toBe("csrf-123");
  });

  it("offers the default skills or a choice, with a running total", async () => {
    const fake = fakeApi({
      ...base,
      "PUT /api/repositories/main/acme/payments/settings": {
        body: {
          ...payments,
          settings: { ...payments.settings, skills: { value: ["security-review"], overridden: true } },
        },
      },
    });
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    const skills = await screen.findByRole("region", { name: "Skills" });
    const defaultsRadio = within(skills).getByRole("radio", { name: "Use the global skills (code-review)" });
    expect(defaultsRadio).toBeChecked();
    expect(within(skills).getByText("Total 52 B of 900 KiB")).toBeInTheDocument();

    await userEvent.click(within(skills).getByRole("radio", { name: "Choose skills" }));
    // Choosing starts from the default list.
    expect(within(skills).getByRole("switch", { name: "Skill code-review" })).toBeChecked();
    expect(within(skills).getByRole("switch", { name: "Skill security-review" })).not.toBeChecked();
    await userEvent.click(within(skills).getByRole("switch", { name: "Skill code-review" }));
    await userEvent.click(within(skills).getByRole("switch", { name: "Skill security-review" }));
    expect(within(skills).getByText("Total 61 B of 900 KiB")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(fake.find("PUT", "/api/repositories/main/acme/payments/settings")[0].body).toEqual({ skills: ["security-review"] });
    expect(await screen.findByText("Saved.")).toBeInTheDocument();
  });

  it("puts a repository back on the default skills with null", async () => {
    const chosen = {
      ...payments,
      settings: { ...payments.settings, skills: { value: ["security-review"], overridden: true } },
    };
    const fake = fakeApi({
      ...base,
      "GET /api/repositories/main/acme/payments": { body: chosen },
      "PUT /api/repositories/main/acme/payments/settings": { body: payments },
    });
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    expect(await screen.findByRole("radio", { name: "Choose skills" })).toBeChecked();
    await userEvent.click(screen.getByRole("radio", { name: /Use the global skills/ }));
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(fake.find("PUT", "/api/repositories/main/acme/payments/settings")[0].body).toEqual({ skills: null });
  });

  it("says when the default skill list is empty", async () => {
    fakeApi({
      ...base,
      "GET /api/skills": { body: librarySkills.map((s) => ({ ...s, inDefaults: false })) },
    });
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    expect(await screen.findByRole("radio", { name: "Use the global skills (none)" })).toBeChecked();
    expect(screen.getByText(/no global skills/i)).toBeInTheDocument();
  });

  it("shows the detected skills with switches, off at first, and .pergent/skills as always on", async () => {
    const fake = fakeApi({
      ...base,
      "GET /api/repositories/main/acme/payments/inputs": { body: detectedInputs },
      "PUT /api/repositories/main/acme/payments/settings": {
        body: { ...payments, settings: { ...payments.settings, repoSkills: { value: ["agent-rules"], overridden: true } } },
      },
    });
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    const section = await screen.findByRole("region", { name: "Skills in the repository" });
    const agent = await within(section).findByRole("switch", { name: "Repository skill agent-rules" });
    expect(agent).not.toBeChecked();
    expect(within(section).getByRole("switch", { name: "Repository skill lint" })).not.toBeChecked();
    expect(agent.closest(".skill")).toHaveTextContent(".agents/skills");
    expect(within(section).getByText(".pergent/skills").closest(".skill")).toHaveTextContent("always on");
    expect(section).toHaveTextContent("Only the SKILL.md text of a skill is used");
    // A skill that can't be read says why and can't be turned on.
    const broken = within(section).getByRole("switch", { name: "Repository skill broken" });
    expect(broken).toBeDisabled();
    expect(broken.closest(".skill")).toHaveTextContent("frontmatter does not parse");

    await userEvent.click(agent);
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(fake.find("PUT", "/api/repositories/main/acme/payments/settings")[0].body).toEqual({ repoSkills: ["agent-rules"] });
  });

  it("keeps the skills turned on and shows one the repository no longer has", async () => {
    const fake = fakeApi({
      ...base,
      "GET /api/repositories/main/acme/payments": {
        body: { ...payments, settings: { ...payments.settings, repoSkills: { value: ["lint", "vanished"], overridden: true } } },
      },
      "GET /api/repositories/main/acme/payments/inputs": {
        body: { ...detectedInputs, detected: detectedInputs.detected.map((d) => (d.name === "lint" ? { ...d, on: true } : d)) },
      },
      "PUT /api/repositories/main/acme/payments/settings": { body: payments },
    });
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    expect(await screen.findByRole("switch", { name: "Repository skill lint" })).toBeChecked();
    const vanished = screen.getByRole("switch", { name: "Repository skill vanished" });
    expect(vanished).toBeChecked();
    expect(vanished.closest(".skill")).toHaveTextContent("not found in the repository");
    await userEvent.click(vanished);
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(fake.find("PUT", "/api/repositories/main/acme/payments/settings")[0].body).toEqual({ repoSkills: ["lint"] });
  });

  it("keeps the detected skills out of the save when they can't be read", async () => {
    const fake = fakeApi({
      ...base,
      "GET /api/repositories/main/acme/payments/inputs": {
        status: 502,
        body: { error: "could not read the repository's skills and instructions from the platform, please try again" },
      },
      "PUT /api/repositories/main/acme/payments/settings": { body: payments },
    });
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    const section = await screen.findByRole("region", { name: "Skills in the repository" });
    expect(await within(section).findByText(/could not read the repository's skills/)).toBeInTheDocument();
    await userEvent.click(await screen.findByRole("switch", { name: "Review drafts" }));
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(fake.find("PUT", "/api/repositories/main/acme/payments/settings")[0].body).toEqual({ reviewDrafts: true });
  });

  it("shows the folder, the version and a file link for each skill a review would use", async () => {
    fakeApi({
      ...base,
      "GET /api/repositories/main/acme/payments/inputs": {
        body: {
          branch: "main",
          skills: [
            { name: "code-review", source: "library", folder: "", version: 2, content: "Review.", url: "" },
            {
              name: "agent-rules",
              source: ".claude/skills",
              folder: ".claude/skills",
              version: 0,
              content: "Be <i>strict</i>.",
              url: "https://gitlab.example.com/acme/payments/-/blob/main/.claude/skills/agent-rules/SKILL.md",
            },
            { name: "evil", source: ".pergent/skills", folder: ".pergent/skills", version: 0, content: "x", url: "javascript:alert(1)" },
            { name: "gone", source: "", folder: "", version: 0, content: "", url: "", problem: 'skill "gone" is not in the skill library' },
          ],
          detected: [],
          instructions: "",
        },
      },
    });
    renderApp("/repos/main/acme/payments?tab=inputs");
    const skills = await screen.findByRole("region", { name: "Skills" });
    const lib = within(skills).getByText("code-review").closest(".skill-doc") as HTMLElement;
    expect(lib).toHaveTextContent("library v2");
    expect(within(lib).queryByRole("link")).not.toBeInTheDocument();

    const folder = within(skills).getByText("agent-rules").closest(".skill-doc") as HTMLElement;
    expect(folder).toHaveTextContent(".claude/skills");
    expect(within(folder).getByRole("link", { name: "View file" })).toHaveAttribute(
      "href",
      "https://gitlab.example.com/acme/payments/-/blob/main/.claude/skills/agent-rules/SKILL.md",
    );
    // Markdown, with any HTML written out as text, never made an element.
    expect(within(folder).getByText("Be <i>strict</i>.")).toBeInTheDocument();
    expect(folder.querySelector("i")).toBeNull();

    // A link that isn't http(s) is never made.
    expect(within(within(skills).getByText("evil").closest(".skill-doc") as HTMLElement).queryByRole("link")).not.toBeInTheDocument();

    const gone = within(skills).getByText("gone").closest(".skill-doc") as HTMLElement;
    expect(gone).toHaveTextContent('skill "gone" is not in the skill library');
  });

  it("shows the resolved skills and instructions", async () => {
    fakeApi({
      ...base,
      "GET /api/repositories/main/acme/payments/inputs": {
        body: {
          branch: "main",
          skills: [
            { name: "code-review", source: "repo", folder: "", version: 0, content: "Repo's own <b>review</b>.", url: "" },
          ],
          detected: [],
          instructions: "Be kind.\nBe brief.",
        },
      },
    });
    renderApp("/repos/main/acme/payments?tab=inputs");
    expect(await screen.findByText(/Read from the default branch/)).toHaveTextContent("main");
    expect(screen.getByText("code-review").closest(".skill")).toHaveTextContent("repo");
    expect(screen.getByText("Repo's own <b>review</b>.")).toBeInTheDocument();
    expect(screen.getByText(/Be kind\./)).toBeInTheDocument();
    expect(within(screen.getByRole("region", { name: "Instructions" })).queryByText("review", { selector: "b" })).toBeNull();
  });

  it("says who can read a team skill whose text is not sent", async () => {
    fakeApi({
      ...base,
      "GET /api/repositories/main/acme/payments/inputs": {
        body: {
          branch: "main",
          skills: [
            { name: "sec", source: "team", folder: "", version: 2, content: "", url: "" },
            { name: "lint", source: "team", folder: "", version: 1, content: "Lint the code.", url: "" },
          ],
          detected: [],
          instructions: "",
        },
      },
    });
    renderApp("/repos/main/acme/payments?tab=inputs");
    const skills = await screen.findByRole("region", { name: "Skills" });
    const sec = within(skills).getByText("sec").closest(".skill-doc") as HTMLElement;
    expect(sec).toHaveTextContent("Only members of the owner team and admins can read this skill.");
    const lint = within(skills).getByText("lint").closest(".skill-doc") as HTMLElement;
    expect(lint).toHaveTextContent("Lint the code.");
    expect(lint).not.toHaveTextContent("Only members of the owner team");
  });

  it("shows the rule list a review would get, with each entry's source, and a problem", async () => {
    const inputs = (rules: unknown) => ({
      body: { branch: "main", skills: [], detected: [], instructions: "", rules },
    });
    fakeApi({
      ...base,
      "GET /api/repositories/main/acme/payments/inputs": inputs({
        builtIn: ["go", "yaml"],
        builtInEntries: [
          { name: "go", paths: ["**/*.go"], rule: "Check the <b>errors</b>." },
          { name: "yaml", paths: ["**/*.yaml", "**/*.yml"], rule: "Check the keys." },
        ],
        problem: "",
        entries: [
          { source: "repo", path: "internal/api/**/*.go", off: false, rule: "Defer <b>rollback</b>." },
          { source: "dashboard:base", path: "**/*.pb.go", off: true, rule: "" },
        ],
      }),
    });
    const { unmount } = renderApp("/repos/main/acme/payments?tab=inputs");
    const rules = await screen.findByRole("region", { name: "Rules" });
    expect(rules).toHaveTextContent("1 repository · 1 rule set · 2 built-in");
    expect(rules).toHaveTextContent("The first entry that matches a file gives it its rule.");
    expect(within(rules).getByText("internal/api/**/*.go").closest(".skill")).toHaveTextContent("repo");
    expect(within(rules).getByText("**/*.pb.go").closest(".skill")).toHaveTextContent("dashboard:base");
    expect(within(rules).getByText("**/*.pb.go").closest(".skill")).toHaveTextContent("off");
    expect(within(rules).getByText("Defer <b>rollback</b>.")).toBeInTheDocument();
    // One list in match order: the repository's, the sets', then each
    // built-in rule as its own row with its globs and its text.
    const rows = [...rules.querySelectorAll("details.skill-doc")].map((d) => d.getAttribute("data-rule"));
    expect(rows).toEqual(["repo|internal/api/**/*.go", "dashboard:base|**/*.pb.go", "built-in|go", "built-in|yaml"]);
    const yaml = rules.querySelector('[data-rule="built-in|yaml"]') as HTMLElement;
    expect(within(yaml).getByText("**/*.yml")).toBeInTheDocument();
    expect(within(yaml).getByText("built-in")).toHaveClass("src");
    expect(within(rules).getByText("Check the <b>errors</b>.")).toBeInTheDocument();
    expect(rules).not.toHaveTextContent(/chosen/i);
    unmount();

    fakeApi({
      ...base,
      "GET /api/repositories/main/acme/payments/inputs": inputs({
        builtIn: [],
        builtInEntries: [],
        problem: ".pergent/rules.yaml: entry 1: needs a rule or off: true",
        entries: [],
      }),
    });
    renderApp("/repos/main/acme/payments?tab=inputs");
    const broken = await screen.findByRole("region", { name: "Rules" });
    expect(broken).toHaveTextContent(".pergent/rules.yaml: entry 1: needs a rule or off: true");
    expect(broken).toHaveTextContent("0 repository · 0 rule sets · 0 built-in");
  });

  it("says on the Rules card when reviews leave the enabled built-in rules out", async () => {
    const off = "Reviews get no built-in rules for now: no review image can load only the enabled built-in rules yet.";
    fakeApi({
      ...base,
      "GET /api/repositories/main/acme/payments": { body: { ...payments, builtInRulesOff: off } },
      "GET /api/repositories/main/acme/payments/inputs": {
        body: {
          branch: "main",
          skills: [],
          detected: [],
          instructions: "",
          rules: { builtIn: ["go"], builtInEntries: [{ name: "go", paths: ["**/*.go"], rule: "x" }], problem: "", entries: [] },
        },
      },
    });
    renderApp("/repos/main/acme/payments?tab=inputs");
    const rules = await screen.findByRole("region", { name: "Rules" });
    expect(within(rules).getByText(off)).toHaveClass("problem");
  });

  it("says when the repository isn't set up yet", async () => {
    fakeApi({
      ...base,
      "GET /api/repositories/main/acme/payments/inputs": {
        status: 503,
        body: { error: "pergent.sh hasn't set this repository up yet; try again in a minute" },
      },
    });
    renderApp("/repos/main/acme/payments?tab=inputs");
    expect(await screen.findByText(/hasn't set this repository up yet/)).toBeInTheDocument();
  });

  it("shows a viewer the knowledge base after the review models, with nothing to change", async () => {
    fakeApi({
      ...base,
      "GET /api/me": { body: viewer },
      "GET /api/repositories/main/acme/payments": { body: repoDetail(repoPayments, "viewer") },
      "GET /api/repositories/main/acme/payments/knowledge": { body: { ...repoKnowledge, canEdit: false } },
    });
    renderApp("/repos/main/acme/payments?tab=inputs");
    const card = await screen.findByRole("region", { name: "Knowledge base" });
    expect(screen.getByRole("region", { name: "Review models" }).compareDocumentPosition(card)).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
    // Open at first, as the review models are here.
    await within(card).findByRole("switch", { name: "Issue tracker" });
    for (const s of within(card).getAllByRole("switch")) expect(s).toBeDisabled();
    expect(within(card).queryByLabelText("Type what an MR description would say")).not.toBeInTheDocument();
  });

  it("does not show a maintainer the knowledge base on this tab: it is on Settings", async () => {
    const fake = fakeApi({
      ...base,
      "GET /api/me": { body: viewer },
      "GET /api/repositories/main/acme/payments": { body: repoDetail(repoPayments, "maintainer") },
    });
    renderApp("/repos/main/acme/payments?tab=inputs");
    await screen.findByRole("region", { name: "Skills" });
    expect(screen.queryByRole("region", { name: "Knowledge base" })).not.toBeInTheDocument();
    expect(fake.calls.filter((c) => c.url.endsWith("/knowledge"))).toHaveLength(0);
  });

  it("lists the setup checks, above the Scan card", async () => {
    const readiness = { latest: null, active: null, checklist: null, canScan: true, configRepo: false, followsDefaults: false, applyBase: [], applyBuiltInBase: [] };
    renderAt("/repos/main/acme/payments?tab=setup", { ...base, "GET /api/repositories/main/acme/payments/readiness": { body: readiness } });
    expect(await screen.findByText(/One approval is enough/)).toBeInTheDocument();
    const needs = screen.getByRole("region", { name: "Needs attention" });
    const scan = await screen.findByRole("region", { name: "Scan" });
    expect(needs.compareDocumentPosition(scan) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  it("reads the old ?tab=readiness address as the Setup tab", async () => {
    renderAt("/repos/main/acme/payments?tab=readiness", base);
    expect(await screen.findByRole("tab", { name: "Setup (1)" })).toHaveAttribute("aria-selected", "true");
  });

  it("tells a viewer that a maintainer or an admin can scan, and a maintainer on a paused repository not", async () => {
    const asViewer = { ...base, "GET /api/repositories/main/acme/payments": { body: repoDetail(repoPayments, "viewer") } };
    const { unmount } = renderAt("/repos/main/acme/payments?tab=setup", asViewer);
    const line = await screen.findByText(/Checked again every hour/);
    expect(line).toHaveTextContent("Checked again every hour, or when the repository is scanned. A maintainer or an admin can scan.");
    unmount();
    const paused = { ...base, "GET /api/repositories/main/acme/payments": { body: { ...repoDetail({ ...repoPayments, paused: true }, "maintainer"), attention: payments.attention } } };
    renderAt("/repos/main/acme/payments?tab=setup", paused);
    expect(await screen.findByText("Checked again every hour, or when the repository is scanned.")).toBeInTheDocument();
    expect(screen.queryByText(/A maintainer or an admin can scan/)).not.toBeInTheDocument();
  });

  it("shows not found for a repository the user can't see", async () => {
    renderAt("/repos/main/acme/secret", base);
    expect(await screen.findByRole("heading", { name: "Not found" })).toBeInTheDocument();
  });

  it("refreshes the page after saving when the address spells the project differently", async () => {
    const saved = { ...payments, settings: { ...payments.settings, reviewDrafts: { value: true, overridden: true } } };
    const fake = fakeApi({
      ...base,
      "GET /api/repositories/main/ACME/Payments": { body: payments },
      "PUT /api/repositories/main/acme/payments/settings": { body: saved },
    });
    renderApp("/repos/main/ACME/Payments?tab=settings", { unfolded: true });
    const drafts = await screen.findByRole("switch", { name: "Review drafts" });
    expect((drafts.closest(".set") as HTMLElement).querySelector(".badge")).toBeNull();
    await userEvent.click(drafts);
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(fake.find("PUT", "/api/repositories/main/acme/payments/settings")).toHaveLength(1);
    const row = (await screen.findByText("Saved.")) && screen.getByRole("switch", { name: "Review drafts" }).closest(".set");
    expect(within(row as HTMLElement).getByText("custom")).toBeInTheDocument();
  });

  it("drops skills no longer in the library when saving the skills", async () => {
    const stale = {
      ...payments,
      settings: { ...payments.settings, skills: { value: ["code-review", "old-skill"], overridden: true } },
    };
    const fake = fakeApi({
      ...base,
      "GET /api/repositories/main/acme/payments": { body: stale },
      "PUT /api/repositories/main/acme/payments/settings": { body: payments },
    });
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    expect(await screen.findByText(/old-skill is no longer in the library/)).toBeInTheDocument();
    await userEvent.click(screen.getByRole("switch", { name: "Skill security-review" }));
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    const [put] = fake.find("PUT", "/api/repositories/main/acme/payments/settings");
    expect(put.body).toEqual({ skills: ["code-review", "security-review"] });
  });

  it("retries a write once with a fresh CSRF token after a CSRF 403", async () => {
    let puts = 0;
    let mes = 0;
    const fake = fakeApi({
      ...base,
      "GET /api/me": () => ({ body: mes++ === 0 ? ssoAdmin : { ...ssoAdmin, csrfToken: "csrf-new" } }),
      "PUT /api/repositories/main/acme/payments/settings": () =>
        puts++ === 0 ? { status: 403, body: { error: "missing or wrong CSRF token", code: "csrf" } } : { body: payments },
    });
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    await userEvent.click(await screen.findByRole("switch", { name: "Review drafts" }));
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByText("Saved.")).toBeInTheDocument();
    const calls = fake.find("PUT", "/api/repositories/main/acme/payments/settings");
    expect(calls.map((c) => c.headers.get("X-CSRF-Token"))).toEqual(["csrf-123", "csrf-new"]);
  });

  it("doesn't retry a 403 that isn't about the CSRF token", async () => {
    const fake = fakeApi({
      ...base,
      "PUT /api/repositories/main/acme/payments/settings": { status: 403, body: { error: "only admins can do this" } },
    });
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    await userEvent.click(await screen.findByRole("switch", { name: "Review drafts" }));
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("only admins can do this");
    expect(fake.find("PUT", "/api/repositories/main/acme/payments/settings")).toHaveLength(1);
    expect(fake.find("GET", "/api/me")).toHaveLength(1);
  });

  describe("Skill results", () => {
    const listPath = "/api/repositories/main/acme/payments/skill-results";

    it("is a tab for a viewer too, after Reviews and Security", async () => {
      renderAt("/repos/main/acme/payments", {
        ...base,
        "GET /api/me": { body: viewer },
        "GET /api/repositories/main/acme/payments": { body: repoDetail(repoPayments, "viewer") },
      });
      const tabs = await screen.findByRole("tablist");
      const names = within(tabs)
        .getAllByRole("tab")
        .map((t) => t.textContent);
      expect(names.slice(0, 3)).toEqual(["Reviews", "Security", "Skill results"]);
    });

    it("lists a row for each skill and severity, in the order it came", async () => {
      const fake = fakeApi({ ...base, [`GET ${listPath}`]: { body: skillResults } });
      renderApp("/repos/main/acme/payments?tab=skill-results");
      const security = (await screen.findByText("security")).closest("tr") as HTMLElement;
      expect(within(security).getByText("blocking")).toBeInTheDocument();
      expect(within(security).getAllByRole("cell").map((c) => c.textContent)).toEqual(["securityblocking", "12", "3", "7", "2", "0", "25%"]);
      const rows = screen.getAllByRole("row").slice(1);
      expect(rows.map((r) => within(r).getAllByRole("cell")[0].textContent)).toEqual(["securityblocking", "code-reviewblocking", "stylesuggestion"]);
      expect(fake.find("GET", listPath)).toHaveLength(1);
    });

    it("shows no percentage under 10 raised", async () => {
      fakeApi({ ...base, [`GET ${listPath}`]: { body: skillResults } });
      renderApp("/repos/main/acme/payments?tab=skill-results");
      const style = (await screen.findByText("style")).closest("tr") as HTMLElement;
      expect(within(style).queryByText(/%/)).not.toBeInTheDocument();
      expect(within(style).getByText("Under 10 raised")).toBeInTheDocument();
    });

    it("reads the 90 days when asked", async () => {
      const fake = fakeApi({
        ...base,
        [`GET ${listPath}`]: { body: skillResults },
        [`GET ${listPath}?days=90`]: { body: [skillResults[1]] },
      });
      renderApp("/repos/main/acme/payments?tab=skill-results");
      await screen.findByText("security");
      await userEvent.selectOptions(screen.getByRole("combobox", { name: "Period" }), "90");
      await waitFor(() => expect(screen.queryByText("security")).not.toBeInTheDocument());
      expect(screen.getByText("code-review")).toBeInTheDocument();
      expect(fake.find("GET", `${listPath}?days=90`)).toHaveLength(1);
    });

    it("says when there is nothing yet", async () => {
      renderAt("/repos/main/acme/payments?tab=skill-results", { ...base, [`GET ${listPath}`]: { body: [] } });
      expect(await screen.findByText("No merged or closed changes in this period yet.")).toBeInTheDocument();
      expect(screen.queryByRole("table")).not.toBeInTheDocument();
    });

    it("says a skill was edited, in days", async () => {
      const edited = new Date(Date.now() - 12.5 * 24 * 3600 * 1000).toISOString();
      renderAt("/repos/main/acme/payments?tab=skill-results", {
        ...base,
        [`GET ${listPath}`]: { body: [{ ...skillResults[0], editedAt: edited }, skillResults[1]] },
      });
      const security = (await screen.findByText("security")).closest("tr") as HTMLElement;
      expect(within(security).getByText("Edited 12 days ago: numbers include the old version")).toBeInTheDocument();
      expect(screen.getAllByText(/Edited/)).toHaveLength(1);
    });

    it("counts the days since an edit: today, 1 day, and a date in the future", async () => {
      const edit = async (ms: number) => {
        const { unmount } = renderAt("/repos/main/acme/payments?tab=skill-results", {
          ...base,
          [`GET ${listPath}`]: { body: [{ ...skillResults[0], editedAt: new Date(Date.now() + ms).toISOString() }] },
        });
        const text = (await screen.findByText(/^Edited /)).textContent;
        unmount();
        return text;
      };
      const tail = ": numbers include the old version";
      expect(await edit(-3600 * 1000)).toBe(`Edited today${tail}`);
      expect(await edit(-30 * 3600 * 1000)).toBe(`Edited 1 day ago${tail}`);
      expect(await edit(5 * 24 * 3600 * 1000)).toBe(`Edited today${tail}`);
    });

    it("shows the error when the results can't be read", async () => {
      renderAt("/repos/main/acme/payments?tab=skill-results", {
        ...base,
        [`GET ${listPath}`]: { status: 500, body: { error: "could not read the results" } },
      });
      expect(await screen.findByRole("alert")).toHaveTextContent("could not read the results");
      expect(screen.queryByRole("table")).not.toBeInTheDocument();
    });

    describe("Skill cost on these changes", () => {
      const tokensPath = `${listPath}/tokens`;
      const heading = "Skill cost on these changes";

      it("shows an admin the tokens per skill and per fixed finding, summed over the skill's rows", async () => {
        const fake = fakeApi({
          ...base,
          [`GET ${listPath}`]: { body: [...skillResults, { ...skillResults[0], severity: "suggestion", fixed: 1 }] },
          [`GET ${tokensPath}`]: { body: skillTokens },
        });
        renderApp("/repos/main/acme/payments?tab=skill-results");
        const section = await screen.findByRole("region", { name: heading });
        expect(within(section).getByRole("heading", { name: heading })).toBeInTheDocument();
        const rows = within(section).getAllByRole("row").slice(1);
        // security fixed 3 + 1; no fixed finding is a dash, not a division by zero.
        expect(rows.map((r) => within(r).getAllByRole("cell").map((c) => c.textContent))).toEqual([
          ["security", "40k", "8k", "48k", "4", "12k"],
          ["code-review", "150k", "30k", "180k", "15", "12k"],
          ["style", "5k", "1k", "6k", "1", "6k"],
          ["docs", "2k", "400", "2.4k", "0", "—"],
        ]);
        expect(fake.find("GET", tokensPath)).toHaveLength(1);
      });

      it("reads the 90 days with the table", async () => {
        const fake = fakeApi({
          ...base,
          [`GET ${listPath}`]: { body: skillResults },
          [`GET ${listPath}?days=90`]: { body: skillResults },
          [`GET ${tokensPath}`]: { body: skillTokens },
          [`GET ${tokensPath}?days=90`]: { body: [skillTokens[0]] },
        });
        renderApp("/repos/main/acme/payments?tab=skill-results");
        await screen.findByRole("region", { name: heading });
        await userEvent.selectOptions(screen.getByRole("combobox", { name: "Period" }), "90");
        await waitFor(() => expect(fake.find("GET", `${tokensPath}?days=90`)).toHaveLength(1));
        const section = screen.getByRole("region", { name: heading });
        await waitFor(() => expect(within(section).getAllByRole("row")).toHaveLength(1 + 1));
      });

      it("shows a skill's name as text", async () => {
        const name = "<img src=x onerror=alert(1)>";
        fakeApi({ ...base, [`GET ${listPath}`]: { body: skillResults }, [`GET ${tokensPath}`]: { body: [{ skill: name, tokens: { in: 1, out: 1 } }] } });
        renderApp("/repos/main/acme/payments?tab=skill-results");
        expect(await screen.findByText(name)).toBeInTheDocument();
        expect(document.querySelector("img")).toBeNull();
      });

      it("says so when no usage was recorded", async () => {
        fakeApi({ ...base, [`GET ${listPath}`]: { body: skillResults }, [`GET ${tokensPath}`]: { body: [] } });
        renderApp("/repos/main/acme/payments?tab=skill-results");
        const section = await screen.findByRole("region", { name: heading });
        expect(within(section).getByText(/No usage recorded/)).toBeInTheDocument();
      });

      it("shows its own error and keeps the results", async () => {
        fakeApi({
          ...base,
          [`GET ${listPath}`]: { body: skillResults },
          [`GET ${tokensPath}`]: { status: 500, body: { error: "could not read the usage" } },
        });
        renderApp("/repos/main/acme/payments?tab=skill-results");
        expect(await screen.findByRole("alert")).toHaveTextContent("could not read the usage");
        expect(screen.getByText("security")).toBeInTheDocument();
      });

      it("is not shown to a user, who never asks for it", async () => {
        const fake = fakeApi({
          ...base,
          "GET /api/me": { body: viewer },
          "GET /api/repositories/main/acme/payments": { body: repoDetail(repoPayments, "viewer") },
          [`GET ${listPath}`]: { body: skillResults },
          [`GET ${tokensPath}`]: { body: skillTokens },
        });
        renderApp("/repos/main/acme/payments?tab=skill-results");
        await screen.findByText("security");
        expect(screen.queryByText(heading)).not.toBeInTheDocument();
        expect(fake.calls.filter((c) => c.url.includes("/tokens"))).toHaveLength(0);
      });
    });

    it("emphasises Addressed", async () => {
      renderAt("/repos/main/acme/payments?tab=skill-results", { ...base, [`GET ${listPath}`]: { body: skillResults } });
      expect((await screen.findByText("25%")).tagName).toBe("B");
    });

    it("shows a skill's name as text", async () => {
      const name = "<img src=x onerror=alert(1)>";
      renderAt("/repos/main/acme/payments?tab=skill-results", {
        ...base,
        [`GET ${listPath}`]: { body: [{ ...skillResults[0], skill: name }] },
      });
      expect(await screen.findByText(name)).toBeInTheDocument();
      expect(document.querySelector("img")).toBeNull();
    });
  });

  describe("Past dismissals", () => {
    const listPath = "/api/repositories/main/acme/payments/past-dismissals";

    it("lists what teaches and stops one finding", async () => {
      let rows = pastDismissals;
      const fake = fakeApi({
        ...base,
        [`GET ${listPath}`]: () => ({ body: rows }),
        [`POST ${listPath}/stop`]: () => {
          rows = rows.filter((r) => r.fingerprint !== "a1b2c3d4e5f6");
          return { body: { status: "stopped" } };
        },
      });
      renderApp("/repos/main/acme/payments?tab=past-dismissals");
      const first = (await screen.findByText("Request body is used before validation")).closest(".row") as HTMLElement;
      expect(within(first).getByText("blocking")).toBeInTheDocument();
      expect(within(first).getByText(/code-review/)).toBeInTheDocument();
      expect(within(first).getByText("api/handler.go")).toBeInTheDocument();
      expect(within(first).getByText("Reason: The body is a constant here")).toBeInTheDocument();
      expect(within(first).getByText(/alice \(gitlab main\)/)).toBeInTheDocument();
      expect(within(first).getByRole("link", { name: "acme/payments !7" })).toHaveAttribute("href", "/reviews/main/acme/payments/7");
      expect(screen.getByText("Name it better")).toBeInTheDocument();

      const ask = vi.spyOn(window, "confirm").mockReturnValue(true);
      await userEvent.click(within(first).getByRole("button", { name: "Stop using the dismissals of Request body is used before validation" }));
      expect(ask).toHaveBeenCalledWith(
        'Stop using the dismissals of "Request body is used before validation"? Later reviews are no longer told about them. This can\'t be undone here.',
      );
      ask.mockRestore();
      const posts = fake.find("POST", `${listPath}/stop`);
      expect(posts).toHaveLength(1);
      expect(posts[0].body).toEqual({ fingerprint: "a1b2c3d4e5f6" });
      // The list is read again and the row is gone.
      await waitFor(() => expect(screen.queryByText("Request body is used before validation")).not.toBeInTheDocument());
      expect(screen.getByText("Name it better")).toBeInTheDocument();
      expect(fake.find("GET", listPath)).toHaveLength(2);
    });

    it("says reviews aren't told when Learn from dismissals is off", async () => {
      const off = repoDetail(repoPayments);
      off.settings.learnFromDismissals = { value: false, overridden: true };
      renderAt("/repos/main/acme/payments?tab=past-dismissals", {
        ...base,
        "GET /api/repositories/main/acme/payments": { body: off },
        [`GET ${listPath}`]: { body: pastDismissals },
      });
      expect(await screen.findByText(/Learn from dismissals is off, so reviews aren't told about these\./)).toBeInTheDocument();
      expect(screen.queryByText(/Reviews of this repository are told about them/)).not.toBeInTheDocument();
      // Stop using is still there: it ends the lesson for when the setting is turned on again.
      expect(screen.getAllByRole("button", { name: /^Stop using the dismissals of / })).toHaveLength(2);
    });

    it("says reviews are told when it is on", async () => {
      renderAt("/repos/main/acme/payments?tab=past-dismissals", { ...base, [`GET ${listPath}`]: { body: pastDismissals } });
      expect(await screen.findByText(/Reviews of this repository are told about them\./)).toBeInTheDocument();
      expect(screen.queryByText(/Learn from dismissals is off/)).not.toBeInTheDocument();
    });

    it("says when nothing teaches", async () => {
      renderAt("/repos/main/acme/payments?tab=past-dismissals", { ...base, [`GET ${listPath}`]: { body: [] } });
      expect(await screen.findByText("No past dismissals are teaching reviews.")).toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Stop using" })).not.toBeInTheDocument();
    });

    it("is for maintainers and admins only", async () => {
      renderAt("/repos/main/acme/payments?tab=past-dismissals", {
        ...base,
        "GET /api/me": { body: viewer },
        "GET /api/repositories/main/acme/payments": { body: repoDetail(repoPayments, "viewer") },
      });
      await screen.findByRole("heading", { name: "acme/payments" });
      expect(screen.queryByRole("tab", { name: "Past dismissals" })).not.toBeInTheDocument();
      expect(screen.getByRole("tab", { name: "Reviews" })).toHaveAttribute("aria-selected", "true");
    });

    it("is offered to a maintainer of the repository", async () => {
      renderAt("/repos/main/acme/payments", {
        ...base,
        "GET /api/me": { body: viewer },
        "GET /api/repositories/main/acme/payments": { body: repoDetail(repoPayments, "maintainer") },
      });
      expect(await screen.findByRole("tab", { name: "Past dismissals" })).toBeInTheDocument();
    });
  });
});

// The linked repositories section: a GitHub repository the dashboard sets up,
// whose links an admin edits.
describe("RepositorySettings: Linked repositories", () => {
  const gadgets = repoDetail(repoGadgets);
  const settingsPath = "/api/repositories/hub/acme/gadgets/settings";
  const linkablePath = "/api/admin/linkable?instance=hub&repo=acme%2Fgadgets";
  const routes = {
    ...base,
    "GET /api/repositories/hub/acme/gadgets": { body: gadgets },
    "GET /api/repositories/hub/acme/gadgets/inputs": { body: noInputs },
    "GET /api/repositories/hub/acme/gadgets/teams": { body: repoTeams },
    "GET /api/repositories/hub/acme/gadgets/chain": { body: chainRepoInherit },
    "GET /api/repositories/hub/acme/gadgets/reviewers": { body: reviewersNone },
    "GET /api/repositories/hub/acme/gadgets/knowledge": { body: repoKnowledge },
    "GET /api/repositories/hub/acme/gadgets/security/settings": { body: securitySettings },
    "GET /api/repositories/hub/acme/gadgets/security/chain": { body: { ...chainRepoInherit, source: "chain", team: "" } },
    [`GET ${linkablePath}`]: { body: linkable },
  };
  const withLinks = (enabled: boolean) => ({
    ...gadgets,
    settings: {
      ...gadgets.settings,
      linkedReposEnabled: { value: enabled, overridden: true },
      linkedRepos: { value: [{ target: "acme/api", watched: ["render/**"], canBlock: true }], overridden: true },
    },
  });
  const section = () => screen.findByRole("region", { name: "Linked repositories" });

  it("shows an admin the switch first, off, with the repositories to link and why some can't be", async () => {
    renderAt("/repos/hub/acme/gadgets?tab=settings", routes);
    const box = await section();
    const switches = within(box).getAllByRole("switch");
    expect(switches[0]).toHaveAccessibleName("Linked repositories");
    expect(switches[0]).not.toBeChecked();
    expect(within(box).getByText(/Off by default/)).toBeInTheDocument();
    // The title is said once.
    expect(within(box).getAllByRole("heading", { name: /Linked repositories/ })).toHaveLength(1);
    expect(box.querySelectorAll(".name")).toHaveLength(0);
    const list = await within(box).findByRole("list", { name: "Repositories to link" });
    expect(within(list).getByRole("button", { name: "Add acme/api" })).toBeInTheDocument();
    expect(within(list).getByText("acme/other-app").closest("[role=listitem]")).toHaveTextContent("another installation");
    expect(within(list).getByText("acme/ghost").closest("[role=listitem]")).toHaveTextContent("can't read it");
  });

  it("saves the switch and a new link with the paths it watches, and nothing else", async () => {
    const saved = withLinks(true);
    const fake = fakeApi({ ...routes, [`PUT ${settingsPath}`]: { body: saved } });
    renderApp("/repos/hub/acme/gadgets?tab=settings", { unfolded: true });
    const box = await section();
    await userEvent.click(within(box).getByRole("switch", { name: "Linked repositories" }));
    await userEvent.click(await within(box).findByRole("button", { name: "Add acme/api" }));
    await userEvent.type(within(box).getByRole("textbox", { name: "Watched paths of acme/api" }), "render/**{Enter}{Enter}scope/** ");
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(fake.find("PUT", settingsPath)[0].body).toEqual({
      linkedReposEnabled: true,
      linkedRepos: [{ target: "acme/api", watched: ["render/**", "scope/**"], canBlock: true }],
    });
    expect(await screen.findByText("Saved.")).toBeInTheDocument();
  });

  it("keeps the links while off, says they are ignored, and sends only a change", async () => {
    const off = withLinks(false);
    const fake = fakeApi({
      ...routes,
      "GET /api/repositories/hub/acme/gadgets": { body: off },
      [`PUT ${settingsPath}`]: { body: off },
    });
    renderApp("/repos/hub/acme/gadgets?tab=settings", { unfolded: true });
    const box = await section();
    expect(within(box).getByText(/ignored until/)).toBeInTheDocument();
    expect(within(box).getByRole("textbox", { name: "Watched paths of acme/api" })).toHaveValue("render/**");
    await userEvent.click(within(box).getByRole("switch", { name: "Can block acme/api" }));
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(fake.find("PUT", settingsPath)[0].body).toEqual({
      linkedRepos: [{ target: "acme/api", watched: ["render/**"], canBlock: false }],
    });
  });

  it("sends null when the last link is removed", async () => {
    const on = withLinks(true);
    const fake = fakeApi({
      ...routes,
      "GET /api/repositories/hub/acme/gadgets": { body: on },
      [`PUT ${settingsPath}`]: { body: gadgets },
    });
    renderApp("/repos/hub/acme/gadgets?tab=settings", { unfolded: true });
    const box = await section();
    await userEvent.click(within(box).getByRole("button", { name: "Remove acme/api" }));
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(fake.find("PUT", settingsPath)[0].body).toEqual({ linkedRepos: null });
  });

  it("shows the server's reason when a link is refused", async () => {
    fakeApi({
      ...routes,
      [`PUT ${settingsPath}`]: {
        status: 400,
        body: { error: "acme/lib: a public repository can't link an internal one: the linked repository must be as open or more open" },
      },
    });
    renderApp("/repos/hub/acme/gadgets?tab=settings", { unfolded: true });
    const box = await section();
    await userEvent.click(await within(box).findByRole("button", { name: "Add acme/lib" }));
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("a public repository can't link an internal one");
  });

  it("is for admins: a maintainer sees no section, asks for no list and sends no link key", async () => {
    const asMaintainer = repoDetail(repoGadgets, "maintainer");
    const fake = fakeApi({
      ...routes,
      "GET /api/repositories/hub/acme/gadgets": { body: asMaintainer },
      [`PUT ${settingsPath}`]: { body: asMaintainer },
    });
    renderApp("/repos/hub/acme/gadgets?tab=settings", { unfolded: true });
    await userEvent.click(await screen.findByRole("switch", { name: "Review drafts" }));
    expect(screen.queryByRole("region", { name: "Linked repositories" })).not.toBeInTheDocument();
    expect(screen.queryByRole("switch", { name: "Linked repositories" })).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(fake.find("PUT", settingsPath)[0].body).toEqual({ reviewDrafts: true });
    expect(fake.find("GET", linkablePath)).toHaveLength(0);
  });

  it("has no Linked repositories card on a GitLab repository, and asks for no list", async () => {
    const fake = fakeApi(base);
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    await screen.findByRole("switch", { name: "Approve clean reviews" });
    expect(screen.queryByRole("region", { name: "Linked repositories" })).not.toBeInTheDocument();
    expect(screen.queryByRole("switch", { name: "Linked repositories" })).not.toBeInTheDocument();
    expect(document.body).not.toHaveTextContent("GitHub only");
    expect(fake.calls.some((c) => c.url.startsWith("/api/admin/linkable"))).toBe(false);
  });

  it("locks a repository the config sets up, and asks for no list", async () => {
    const fromConfig = repoDetail({ ...repoGadgets, source: "config" });
    fromConfig.settings.linkedRepos = { value: [{ target: "acme/api", watched: [], canBlock: true }], overridden: true };
    const fake = fakeApi({ ...routes, "GET /api/repositories/hub/acme/gadgets": { body: fromConfig } });
    renderApp("/repos/hub/acme/gadgets?tab=settings", { unfolded: true });
    const box = await section();
    expect(within(box).getByRole("switch", { name: "Linked repositories" })).toBeDisabled();
    expect(within(box).getByRole("textbox", { name: "Watched paths of acme/api" })).toBeDisabled();
    expect(within(box).queryByRole("list", { name: "Repositories to link" })).not.toBeInTheDocument();
    expect(fake.find("GET", linkablePath)).toHaveLength(0);
  });

  it("says in a maintainer's reset confirmation that the links stay", async () => {
    fakeApi({ ...routes, "GET /api/repositories/hub/acme/gadgets": { body: repoDetail(repoGadgets, "maintainer") } });
    const confirm = vi.spyOn(window, "confirm").mockReturnValue(false);
    renderApp("/repos/hub/acme/gadgets?tab=settings", { unfolded: true });
    await userEvent.click(await screen.findByRole("button", { name: "Clear all settings" }));
    expect(confirm).toHaveBeenCalledWith(expect.stringContaining("linked repositories"));
    confirm.mockRestore();
  });
});

const detectedInputs = {
  branch: "main",
  skills: [],
  detected: [
    { name: "agent-rules", folder: ".agents/skills", on: false },
    { name: "lint", folder: ".claude/skills", on: false },
    { name: "broken", folder: ".github/skills", problem: "frontmatter does not parse", on: false },
  ],
  instructions: "",
};

describe("RepositoryDetail while paused, and Remove", () => {
  const tools = repoDetail(repoToolsPaused);
  const pausedRoutes = {
    ...base,
    "GET /api/repositories/main/acme/tools": { body: tools },
    "GET /api/repositories/main/acme/tools/inputs": { body: noInputs },
    "GET /api/reviews?project=acme%2Ftools&days=90": { body: { items: [], nextCursor: "" } },
    "GET /api/repositories/main/acme/tools/teams": { body: repoTeams },
    "GET /api/repositories/main/acme/tools/chain": { body: chainRepoInherit },
    "GET /api/repositories/main/acme/tools/reviewers": { body: reviewersNone },
  };
  const waitingChange = {
    number: 5,
    head: "a".repeat(40),
    title: "Add a tool",
    author: "stranger",
    webUrl: "",
    since: "2026-11-18T09:00:00Z",
    reason: "untrusted_author" as const,
  };

  it("shows the Paused note on a paused repository", async () => {
    renderAt("/repos/main/acme/tools", pausedRoutes);
    expect(await screen.findByRole("note", { name: "Paused" })).toHaveTextContent("pergent doesn't review this repository");
    expect(screen.getByText((_, el) => el?.classList.contains("sub") === true && /GitLab · main · paused in the dashboard/.test(el.textContent ?? ""))).toBeInTheDocument();
  });

  it("has no Paused note on a running repository", async () => {
    renderAt("/repos/main/acme/payments", base);
    expect(await screen.findByRole("heading", { name: "acme/payments" })).toBeInTheDocument();
    expect(screen.queryByRole("note", { name: "Paused" })).not.toBeInTheDocument();
  });

  it("hides Start review while paused", async () => {
    renderAt("/repos/main/acme/tools", { ...pausedRoutes, "GET /api/repositories/main/acme/tools": { body: { ...tools, waiting: [waitingChange] } } });
    expect(await screen.findByRole("region", { name: "Waiting for a start" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Start review/ })).not.toBeInTheDocument();
  });

  // removeCard waits for the Settings tab's Remove repository card and checks
  // it is the tab's last card.
  const removeCard = async () => {
    const card = await screen.findByRole("region", { name: "Remove repository" });
    const cards = screen.getByRole("tabpanel").querySelectorAll('[data-slot="card"]');
    expect(cards[cards.length - 1]).toBe(card);
    return card;
  };

  it("has no Remove on the Reviews tab", async () => {
    renderAt("/repos/main/acme/tools", pausedRoutes);
    expect(await screen.findByRole("tab", { name: "Reviews" })).toHaveAttribute("aria-selected", "true");
    expect(screen.queryByRole("button", { name: "Remove repository" })).not.toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "Remove repository" })).not.toBeInTheDocument();
  });

  it("puts Remove in the last card of the Settings tab of a paused repository", async () => {
    renderAt("/repos/main/acme/tools?tab=settings", pausedRoutes);
    const card = await removeCard();
    expect(within(card).getByRole("heading", { name: /^Remove repository/ })).toBeInTheDocument();
    expect(card).toHaveTextContent(
      "Its settings and team links are deleted, and its webhook and clone credentials are removed. This cannot be undone.",
    );
    expect(removeButton(card)).toBeEnabled();
  });

  it("puts Remove in the last card of the Settings tab of a running repository", async () => {
    renderAt("/repos/main/acme/payments?tab=settings", base);
    const card = await removeCard();
    expect(removeButton(card)).toBeInTheDocument();
  });

  it("removes a repository after the confirm, and goes back to the list", async () => {
    const confirm = vi.fn(() => true);
    vi.stubGlobal("confirm", confirm);
    const fake = fakeApi({
      ...pausedRoutes,
      "DELETE /api/repositories/main/acme/tools": { body: { ...tools, repo: { ...repoToolsPaused, paused: false } } },
      "GET /api/repositories": { body: [] },
    });
    renderApp("/repos/main/acme/tools?tab=settings", { unfolded: true });
    await userEvent.click(removeButton(await removeCard()));
    expect(confirm).toHaveBeenCalledWith(
      "Remove acme/tools from pergent? Its settings and team links are deleted, and its webhook and clone credentials are removed. This can't be undone.",
    );
    await waitFor(() => expect(fake.find("DELETE", "/api/repositories/main/acme/tools")).toHaveLength(1));
    expect(await screen.findByRole("heading", { name: "Repositories" })).toBeInTheDocument();
  });

  it("sends nothing when the Remove confirm is cancelled", async () => {
    vi.stubGlobal("confirm", vi.fn(() => false));
    const fake = fakeApi(pausedRoutes);
    renderApp("/repos/main/acme/tools?tab=settings", { unfolded: true });
    await userEvent.click(removeButton(await removeCard()));
    expect(fake.find("DELETE", "/api/repositories/main/acme/tools")).toHaveLength(0);
  });

  it("has no Remove for a config repository", async () => {
    renderAt("/repos/main/acme/widgets?tab=settings", base);
    expect(await screen.findByRole("region", { name: "Teams" })).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "Remove repository" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Remove repository" })).not.toBeInTheDocument();
  });

  it("has no Remove for a maintainer, on the Settings tab either", async () => {
    renderAt("/repos/main/acme/tools?tab=settings", {
      ...pausedRoutes,
      "GET /api/repositories/main/acme/tools": { body: repoDetail(repoToolsPaused, "maintainer") },
    });
    expect(await screen.findByRole("tab", { name: "Settings" })).toHaveAttribute("aria-selected", "true");
    expect(await screen.findByRole("region", { name: "Review models" })).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "Remove repository" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Remove repository" })).not.toBeInTheDocument();
  });
});
// The code graph is experimental and has no dashboard switch: even an
// install that keeps graphs shows no Code graph card on Settings.
describe("RepositoryDetail code graph", () => {
  it("shows no code graph card on the settings tab", async () => {
    fakeApi({ ...base, "GET /api/repositories/main/acme/payments": { body: { ...payments, graph: { ...payments.graph, available: true } } } });
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    expect(await screen.findByRole("tab", { name: "Settings" })).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "Code graph" })).not.toBeInTheDocument();
    expect(screen.queryByRole("checkbox", { name: /code graph/i })).not.toBeInTheDocument();
  });
});

function renderAt(path: string, routes: Parameters<typeof fakeApi>[0]) {
  fakeApi(routes);
  return renderApp(path, { unfolded: path.includes("tab=settings") });
}

describe("RepositoryDetail: switching on a paused repository", () => {
  const tools = repoDetail(repoToolsPaused);
  const routes = {
    ...base,
    "GET /api/repositories/main/acme/tools": { body: tools },
    "GET /api/repositories/main/acme/tools/inputs": { body: noInputs },
    "GET /api/reviews?project=acme%2Ftools&days=90": { body: { items: [], nextCursor: "" } },
  };

  it("lets an admin switch it on from the Paused note", async () => {
    const fake = fakeApi({ ...routes, "PUT /api/admin/repositories/main/acme/tools": { body: tools } });
    renderApp("/repos/main/acme/tools");
    const note = await screen.findByRole("note", { name: "Paused" });
    await userEvent.click(within(note).getByRole("button", { name: "Resume" }));
    expect(fake.find("PUT", "/api/admin/repositories/main/acme/tools")[0].body).toEqual({ enabled: true });
  });

  it("tells anyone else that an admin switches it on", async () => {
    fakeApi({ ...routes, "GET /api/repositories/main/acme/tools": { body: repoDetail(repoToolsPaused, "maintainer") } });
    renderApp("/repos/main/acme/tools");
    const note = await screen.findByRole("note", { name: "Paused" });
    expect(note).toHaveTextContent("An admin can switch it on again.");
    expect(within(note).queryByRole("button", { name: "Resume" })).not.toBeInTheDocument();
  });
});

describe("RepositoryDetail: tabs in the address", () => {
  it("puts each tab in the address", async () => {
    renderAt("/repos/main/acme/payments", base);
    await userEvent.click(await screen.findByRole("tab", { name: "Skills & instructions" }));
    expect(screen.getByTestId("location")).toHaveTextContent("/repos/main/acme/payments?tab=inputs");
    await userEvent.click(screen.getByRole("tab", { name: "Setup (1)" }));
    expect(screen.getByTestId("location")).toHaveTextContent("?tab=setup");
  });
});

describe("RepositoryDetail: owner-team buttons follow the actions flags", () => {
  const flags = (a: Partial<RepoActionsView>, o: Partial<RepositoryDetailView> = {}) => ({
    ...repoDetail(repoPayments, "maintainer"),
    ownerTeam: { id: 2, name: "Payments", open: true, viaInstance: false },
    ...o,
    actions: { pause: false, resume: false, remove: false, release: false, ...a },
  });
  const at = (view: RepositoryDetailView) => ({ ...base, "GET /api/repositories/main/acme/payments": { body: view } });

  it("shows Pause and Release ownership only for the flags that are true", async () => {
    const first = renderAt("/repos/main/acme/payments", at(flags({ pause: true, release: true })));
    expect(await screen.findByRole("button", { name: "Pause" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Release ownership" })).toBeInTheDocument();
    first.unmount();
    renderAt("/repos/main/acme/payments", at(flags({})));
    await screen.findByRole("heading", { name: "acme/payments" });
    expect(screen.queryByRole("button", { name: "Pause" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Release ownership" })).not.toBeInTheDocument();
  });

  it("Pause sends enabled false", async () => {
    const view = flags({ pause: true });
    const fake = fakeApi({ ...at(view), "PUT /api/admin/repositories/main/acme/payments": { body: view } });
    renderApp("/repos/main/acme/payments");
    await userEvent.click(await screen.findByRole("button", { name: "Pause" }));
    expect(fake.find("PUT", "/api/admin/repositories/main/acme/payments")[0].body).toEqual({ enabled: false });
  });

  it("Release ownership asks first, then POSTs {}", async () => {
    const confirm = vi.fn(() => true);
    vi.stubGlobal("confirm", confirm);
    const view = flags({ release: true });
    const fake = fakeApi({ ...at(view), "POST /api/repositories/main/acme/payments/release": { body: { ...view, ownerTeam: null } } });
    const { client } = renderApp("/repos/main/acme/payments");
    const spy = vi.spyOn(client, "invalidateQueries");
    await userEvent.click(await screen.findByRole("button", { name: "Release ownership" }));
    expect(confirm).toHaveBeenCalledWith(
      "Release ownership of acme/payments? Payments keeps access, and the repository has no owner team until a team claims it.",
    );
    expect(fake.find("POST", "/api/repositories/main/acme/payments/release")[0].body).toEqual({});
    // The knowledge base is the owner team's: it is read again.
    await vi.waitFor(() => expect(spy).toHaveBeenCalledWith({ queryKey: ["repo-knowledge"] }));
  });

  it("Release ownership names the team skills the repository uses", async () => {
    const confirm = vi.fn<(text: string) => boolean>(() => true);
    vi.stubGlobal("confirm", confirm);
    const view = flags({ release: true });
    view.settings.skills = { value: ["lint", "team:sec"], overridden: true };
    fakeApi({ ...at(view), "POST /api/repositories/main/acme/payments/release": { body: { ...view, ownerTeam: null } } });
    renderApp("/repos/main/acme/payments");
    await userEvent.click(await screen.findByRole("button", { name: "Release ownership" }));
    expect(confirm.mock.calls[0][0]).toContain(
      "This repository uses 1 skills of Payments: its reviews will fail until they are removed from its list.",
    );
  });

  it("sends nothing when the release confirm is cancelled", async () => {
    vi.stubGlobal("confirm", vi.fn(() => false));
    const fake = fakeApi(at(flags({ release: true })));
    renderApp("/repos/main/acme/payments");
    await userEvent.click(await screen.findByRole("button", { name: "Release ownership" }));
    expect(fake.find("POST", "/api/repositories/main/acme/payments/release")).toHaveLength(0);
  });

  it("shows Resume on the Paused note from the resume flag, for a maintainer too", async () => {
    const paused = { ...repoDetail(repoToolsPaused, "maintainer"), actions: { pause: false, resume: true, remove: false, release: false } };
    const routes = { ...base, "GET /api/repositories/main/acme/tools": { body: paused } };
    const first = renderAt("/repos/main/acme/tools", routes);
    const note = await screen.findByRole("note", { name: "Paused" });
    expect(within(note).getByRole("button", { name: "Resume" })).toBeInTheDocument();
    first.unmount();
    renderAt("/repos/main/acme/tools", {
      ...routes,
      "GET /api/repositories/main/acme/tools": { body: { ...paused, actions: { ...paused.actions, resume: false } } },
    });
    expect(within(await screen.findByRole("note", { name: "Paused" })).queryByRole("button", { name: "Resume" })).not.toBeInTheDocument();
  });
});

describe("RepositoryDetail: the Security tab", () => {
  const names = () => within(screen.getByRole("tablist")).getAllByRole("tab").map((t) => t.textContent);

  it("the Security tab comes right after Reviews", async () => {
    renderAt("/repos/main/acme/payments", { ...base, "GET /api/repositories/main/acme/payments": { body: repoDetail(repoPayments, "viewer") } });
    await screen.findByRole("heading", { name: "acme/payments" });
    expect(names()).toEqual(["Reviews", "Security", "Skill results", "Skills & instructions", "Setup (1)"]);
    cleanup();
    renderAt("/repos/main/acme/payments", { ...base, "GET /api/repositories/main/acme/payments": { body: repoDetail(repoPayments, "maintainer") } });
    await screen.findByRole("heading", { name: "acme/payments" });
    expect(names().slice(0, 3)).toEqual(["Reviews", "Security", "Skill results"]);
  });
});
