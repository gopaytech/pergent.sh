import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { TeamUsageView } from "../api";
import { fakeApi } from "../test/fakeApi";
import { maintainer, myTeams, teamPagePayments, tok, fiveParts } from "../test/fixtures";
import { renderApp } from "../test/render";

afterEach(() => vi.unstubAllGlobals());

const usage: TeamUsageView = {
  days: 30,
  tokens: fiveParts,
  tests: tok(0, 0),
  reviews: 12,
  daily: [
    { day: "2026-11-06", tokens: tok(600_000, 150_000) },
    { day: "2026-11-07", tokens: tok(400_000, 50_000) },
  ],
  repositories: [
    {
      instance: "main",
      project: "acme/payments",
      tokens: tok(900_000, 100_000),
      reviews: 9,
    },
    {
      instance: "main",
      project: "acme/widgets",
      tokens: tok(100_000, 100_000),
      reviews: 3,
    },
  ],
  models: [
    {
      provider: "anthropic",
      name: "sonnet",
      tokens: tok(800_000, 150_000),
      runs: 20,
      failed: 0,
    },
    {
      provider: "",
      name: "local",
      tokens: tok(200_000, 50_000),
      runs: 5,
      failed: 0,
    },
  ],
  partialRange: false,
};

const path = "/api/teams/2/usage?days=30";
const routes = (body: TeamUsageView = usage, p = path) => ({
  "GET /api/me": { body: maintainer },
  "GET /api/me/teams": { body: myTeams },
  "GET /api/teams/2": { body: teamPagePayments },
  [`GET ${p}`]: { body },
});

const cells = (row: HTMLElement) =>
  within(row)
    .getAllByRole("cell")
    .map((c) => c.textContent);
const bodyRows = (region: HTMLElement) => within(region).getAllByRole("row").slice(1);
const location = () => new URLSearchParams(screen.getByTestId("location").textContent?.split("?")[1] ?? "");

describe("Team Usage tab", () => {
  it("shows the totals, the chart and the repositories, busiest first, with a column for each kind", async () => {
    fakeApi(routes());
    renderApp("/teams/2?tab=usage");
    expect(await screen.findByRole("region", { name: "Totals" })).toBeInTheDocument();
    const repos = await screen.findByRole("region", { name: "Repositories" });
    const rows = bodyRows(repos);
    expect(cells(rows[0])).toEqual(["main/acme/payments", "9", "900k", "0", "0", "100k", "0", "1M"]);
    expect(rows.map((r) => cells(r)[0])).toEqual(["main/acme/payments", "main/acme/widgets"]);
    expect(within(repos).getByRole("link", { name: "main/acme/payments" })).toHaveAttribute("href", "/repos/main/acme/payments");
    expect(screen.queryByRole("link", { name: "Download result" })).toBeNull();
    expect(document.querySelector(".stat, progress, [style]")).toBeNull();
  });

  it("puts the tabs Repositories and Models under the chart and keeps tab=usage when one is picked", async () => {
    fakeApi(routes());
    renderApp("/teams/2?tab=usage");
    await screen.findByRole("region", { name: "Repositories" });
    // The team page has its own tabs; the usage tabs are the second list.
    await userEvent.click(
      within(screen.getAllByRole("tablist")[1]).getByRole("tab", {
        name: "Models",
      }),
    );
    const models = await screen.findByRole("region", { name: "Models" });
    expect(bodyRows(models).map((r) => cells(r).slice(0, 3))).toEqual([
      ["sonnet", "anthropic", "20"],
      ["local", "—", "5"],
    ]);
    expect(location().get("tab")).toBe("usage");
    expect(location().get("view")).toBe("models");
  });

  it("asks for 7 days at once from ?days=7", async () => {
    const seven = fakeApi(routes({ ...usage, days: 7 }, "/api/teams/2/usage?days=7"));
    renderApp("/teams/2?tab=usage&days=7");
    await screen.findByRole("region", { name: "Totals" });
    expect(seven.find("GET", "/api/teams/2/usage?days=7")).toHaveLength(1);
    expect(seven.find("GET", "/api/teams/2/usage?days=30")).toHaveLength(0);
  });

  it("asks for chosen dates", async () => {
    const dates = fakeApi(routes(usage, "/api/teams/2/usage?from=2026-11-01&to=2026-11-07"));
    renderApp("/teams/2?tab=usage&from=2026-11-01&to=2026-11-07");
    await screen.findByRole("region", { name: "Totals" });
    expect(dates.find("GET", "/api/teams/2/usage?from=2026-11-01&to=2026-11-07")).toHaveLength(1);
  });

  it("the period select asks for days=7 and keeps tab=usage", async () => {
    const fake = fakeApi({
      ...routes(),
      "GET /api/teams/2/usage?days=7": { body: { ...usage, days: 7 } },
    });
    renderApp("/teams/2?tab=usage");
    await screen.findByRole("region", { name: "Totals" });
    await userEvent.selectOptions(screen.getByRole("combobox", { name: "Period" }), "7");
    await vi.waitFor(() => expect(fake.find("GET", "/api/teams/2/usage?days=7")).toHaveLength(1));
    expect(location().get("tab")).toBe("usage");
  });

  it("a kind button keeps tab=usage and shows the kinds in the table", async () => {
    fakeApi(routes());
    renderApp("/teams/2?tab=usage&kinds=in,out");
    const repos = await screen.findByRole("region", { name: "Repositories" });
    expect(
      within(repos)
        .getAllByRole("columnheader")
        .map((h) => (h.textContent ?? "").replace(/[▼▲]/g, "")),
    ).toEqual(["Repository", "Reviews", "Input", "Output", "Total"]);
    expect(location().get("tab")).toBe("usage");
  });

  it("partialRange shows Counts reviews since v0.19.0, and false does not", async () => {
    fakeApi(routes({ ...usage, partialRange: true }));
    const first = renderApp("/teams/2?tab=usage");
    expect(await screen.findByText("Counts reviews since v0.19.0")).toBeInTheDocument();
    first.unmount();
    fakeApi(routes());
    renderApp("/teams/2?tab=usage");
    await screen.findByRole("region", { name: "Totals" });
    expect(screen.queryByText(/since v0\.19\.0/)).not.toBeInTheDocument();
  });

  it("says that the total holds the Tests of its knowledge sources too", async () => {
    fakeApi(routes());
    renderApp("/teams/2?tab=usage");
    expect(await screen.findByText(/^Tokens of the reviews in the repositories this team owns, and of the Tests of its knowledge sources: /)).toBeInTheDocument();
  });

  it("says how much of the total the Tests of its knowledge sources used, and nothing without one", async () => {
    fakeApi(routes({ ...usage, tests: tok(12_000, 345) }));
    const first = renderApp("/teams/2?tab=usage&kinds=out");
    const totals = await screen.findByRole("region", { name: "Totals" });
    expect(within(totals).getByText("Knowledge base tests: 345 of these tokens")).toBeInTheDocument();
    first.unmount();
    fakeApi(routes());
    renderApp("/teams/2?tab=usage");
    expect(await screen.findByRole("region", { name: "Totals" })).not.toHaveTextContent("Knowledge base tests");
  });

  it("no usage shows an empty row", async () => {
    fakeApi(
      routes({
        ...usage,
        tokens: tok(0, 0),
        reviews: 0,
        daily: [],
        repositories: [],
        models: [],
      }),
    );
    renderApp("/teams/2?tab=usage");
    const repos = await screen.findByRole("region", { name: "Repositories" });
    expect(within(repos).getByText("No usage in this period.")).toBeInTheDocument();
  });
});
