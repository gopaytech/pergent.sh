import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { ChainView } from "./api";
import { fakeApi } from "./test/fakeApi";
import {
  chainRepoCustom,
  chainRepoInherit,
  chainTeam,
  choice,
  entryOpus,
  entrySonnet,
  entryTeamQwen,
  librarySkills,
  maintainer,
  myTeams,
  repoDetail,
  repoPayments,
  repoTeams,
  securitySettings,
  ssoAdmin,
  teamLimitsPayments,
  teamModelsPayments,
  teamPagePayments,
} from "./test/fixtures";
import { renderApp } from "./test/render";

afterEach(() => vi.unstubAllGlobals());

const title = "Security scan models";
const help = "Tried in order. If one fails or hits its limit, the next one is used. A scan uses only the first usable one.";
const teamPath = "/api/teams/2/security/chain";

// The list a team shows with each source: its own entries, then another level's.
const ownTeam: ChainView = { ...chainTeam, source: "team" };
const view = (source: ChainView["source"], extra: Partial<ChainView> = {}): ChainView => ({ ...ownTeam, source, ...extra });

const teamRoutes = (scan: ChainView) => ({
  "GET /api/me": { body: maintainer },
  "GET /api/me/teams": { body: myTeams },
  "GET /api/teams/2": { body: { ...teamPagePayments, role: "maintainer" } },
  "GET /api/teams/2/models": { body: teamModelsPayments },
  "GET /api/teams/2/chain": { body: chainTeam },
  "GET /api/teams/2/limits": { body: teamLimitsPayments },
  [`GET ${teamPath}`]: { body: scan },
});

const teamCard = () => screen.findByRole("region", { name: title });

describe("ScanModelsCard on the team page", () => {
  it("shows the title, the help line, and the names in order", async () => {
    fakeApi(teamRoutes(ownTeam));
    renderApp("/teams/2?tab=models");
    const box = await teamCard();
    expect(box).toHaveTextContent(help);
    expect(await within(box).findByRole("list", { name: "Scan models" })).toBeInTheDocument();
    expect(within(box).getAllByRole("listitem").map((i) => i.textContent)).toEqual([
      expect.stringContaining("qwen3.5"),
      expect.stringContaining("Claude Sonnet"),
    ]);
  });

  it.each([
    ["repository", "overridden here"],
    ["team", "team Payments"],
    ["global", "default"],
    ["chain", "same as review models"],
  ] as const)("shows the badge for source %s", async (source, badge) => {
    fakeApi(teamRoutes(view(source, { team: "Payments" })));
    renderApp("/teams/2?tab=models");
    const box = await teamCard();
    expect(await within(box).findByText(badge)).toBeInTheDocument();
  });

  it("Save sends PUT with the entries", async () => {
    const choices = [choice(entryTeamQwen), choice(entrySonnet), choice(entryOpus)];
    const fake = fakeApi({ ...teamRoutes(view("team", { choices })), [`PUT ${teamPath}`]: { body: view("team", { choices }) } });
    renderApp("/teams/2?tab=models");
    const box = await teamCard();
    await userEvent.click(await within(box).findByRole("button", { name: "Edit scan models" }));
    await userEvent.selectOptions(await within(box).findByRole("combobox", { name: "Entry to add" }), "Claude Opus (global)");
    await userEvent.click(within(box).getByRole("button", { name: "Add" }));
    await userEvent.click(within(box).getByRole("button", { name: "Save chain" }));
    await vi.waitFor(() => expect(fake.find("PUT", teamPath)).toHaveLength(1));
    expect(fake.find("PUT", teamPath)[0].body).toEqual({
      entries: [
        { source: "team", id: "t-qwen" },
        { source: "global", id: "m-sonnet" },
        { source: "global", id: "m-opus" },
      ],
    });
    expect(await within(box).findByRole("status")).toHaveTextContent("Saved.");
  });

  it("Clear without a reset path sends PUT with no entries", async () => {
    const fake = fakeApi({ ...teamRoutes(ownTeam), [`PUT ${teamPath}`]: { body: view("chain", { entries: [] }) } });
    vi.stubGlobal("confirm", () => true);
    renderApp("/teams/2?tab=models");
    const box = await teamCard();
    await userEvent.click(await within(box).findByRole("button", { name: "Clear scan models" }));
    await vi.waitFor(() => expect(fake.find("PUT", teamPath)).toHaveLength(1));
    expect(fake.find("PUT", teamPath)[0].body).toEqual({ entries: [] });
    expect(await within(box).findByText("same as review models")).toBeInTheDocument();
  });

  it("a read-only list shows no Edit and no Clear", async () => {
    fakeApi(teamRoutes(view("team", { readOnly: true, choices: [] })));
    renderApp("/teams/2?tab=models");
    const box = await teamCard();
    expect(await within(box).findByText("team Payments")).toBeInTheDocument();
    expect(within(box).queryByRole("button", { name: "Edit scan models" })).not.toBeInTheDocument();
    expect(within(box).queryByRole("button", { name: "Clear scan models" })).not.toBeInTheDocument();
  });
});

describe("ScanModelsCard on the repository Settings tab", () => {
  const payments = "/api/repositories/main/acme/payments";
  const scan = `${payments}/security/chain`;
  const inherited: ChainView = { ...chainRepoInherit, source: "team" };
  const routes = (chain: ChainView) => ({
    "GET /api/skills": { body: librarySkills },
    [`GET ${payments}/inputs`]: { body: { branch: "main", skills: [], detected: [], instructions: "" } },
    [`GET ${payments}/teams`]: { body: repoTeams },
    "GET /api/me": { body: ssoAdmin },
    [`GET ${payments}`]: { body: repoDetail(repoPayments) },
    [`GET ${payments}/chain`]: { body: chainRepoInherit },
    [`GET ${payments}/reviewers`]: { body: { reviewers: [], judge: null, warnings: [], addRefusal: "" } },
    [`GET ${payments}/security/settings`]: { body: securitySettings },
    [`GET ${scan}`]: { body: chain },
  });
  const repoCard = () => screen.findByRole("region", { name: title });

  it("clears with POST reset and shows the list it falls back to", async () => {
    const fake = fakeApi({ ...routes(chainRepoCustom), [`POST ${scan}/reset`]: { body: inherited } });
    vi.stubGlobal("confirm", () => true);
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    const box = await repoCard();
    expect(await within(box).findByText("overridden here")).toBeInTheDocument();
    await userEvent.click(within(box).getByRole("button", { name: "Clear scan models" }));
    await vi.waitFor(() => expect(fake.find("POST", `${scan}/reset`)).toHaveLength(1));
    expect(fake.find("PUT", scan)).toHaveLength(0);
    expect(await within(box).findByText("team Payments")).toBeInTheDocument();
  });

  it("Edit starts from the list shown, and Save sends PUT on the repository path", async () => {
    const fake = fakeApi({ ...routes(inherited), [`PUT ${scan}`]: { body: chainRepoCustom } });
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    const box = await repoCard();
    await userEvent.click(await within(box).findByRole("button", { name: "Edit scan models" }));
    await userEvent.selectOptions(await within(box).findByRole("combobox", { name: "Entry to add" }), "Claude Opus (global)");
    await userEvent.click(within(box).getByRole("button", { name: "Add" }));
    await userEvent.click(within(box).getByRole("button", { name: "Save chain" }));
    await vi.waitFor(() => expect(fake.find("PUT", scan)).toHaveLength(1));
    expect(fake.find("PUT", scan)[0].body).toEqual({
      entries: [
        { source: "team", id: "t-qwen" },
        { source: "global", id: "m-sonnet" },
        { source: "global", id: "m-opus" },
      ],
    });
  });

  it("a paused repository shows no Edit and no Clear", async () => {
    const paused = repoDetail({ ...repoPayments, paused: true, on: false, health: "paused" });
    fakeApi({ ...routes(chainRepoCustom), [`GET ${payments}`]: { body: paused } });
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    const box = await repoCard();
    expect(await within(box).findByText("overridden here")).toBeInTheDocument();
    expect(within(box).queryByRole("button", { name: "Edit scan models" })).not.toBeInTheDocument();
    expect(within(box).queryByRole("button", { name: "Clear scan models" })).not.toBeInTheDocument();
  });

  it("is the card right after Review models, and the Security scan card has no model row", async () => {
    fakeApi(routes(chainRepoCustom));
    renderApp("/repos/main/acme/payments?tab=settings", { unfolded: true });
    const box = await repoCard();
    expect(box.previousElementSibling).toBe(screen.getByRole("region", { name: "Review models" }));
    const scanCard = screen.getByRole("region", { name: "Security scan" });
    expect(within(scanCard).queryByText("Scan model")).not.toBeInTheDocument();
    const head = within(scanCard).getByRole("button", { name: /^Security scan/ });
    expect(head).toHaveTextContent("limits, findings in reviews");
    expect(head).not.toHaveTextContent(/model/i);
  });

  it("folds to the names in order", async () => {
    fakeApi(routes(chainRepoCustom));
    renderApp("/repos/main/acme/payments?tab=settings");
    const head = await screen.findByRole("button", { name: /^Security scan models/ });
    await vi.waitFor(() => expect(head).toHaveTextContent("Claude Opus"));
  });
});
