import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";

import { fakeApi } from "../test/fakeApi";
import { operator, tok, usageOverview, usageRepository, viewer } from "../test/fixtures";
import { renderApp } from "../test/render";

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

const overviewPath = "/api/admin/usage?days=30";
const repoPath = "/api/repositories/main/acme/payments/usage?days=30";

// cells is the text of each cell of a row.
const cells = (row: HTMLElement) => within(row).getAllByRole("cell").map((c) => c.textContent);
// bodyRows are the rows of a region's table, without the heads.
const bodyRows = (region: HTMLElement) => within(region).getAllByRole("row").slice(1);
// heads are the column heads of a region's table, without the sort arrows.
const heads = (region: HTMLElement) => within(region).getAllByRole("columnheader").map((h) => (h.textContent ?? "").replace(/[▼▲]/g, ""));
// download is the Download result link of the page header.
const download = () => within(screen.getByRole("heading", { level: 1, name: "Usage" }).closest(".top") as HTMLElement).getByRole("link", { name: "Download result" });
const location = () => new URLSearchParams(screen.getByTestId("location").textContent?.split("?")[1] ?? "");

describe("Usage", () => {
  it("lists the repositories, biggest total first, with a column for each kind", async () => {
    fakeApi({ "GET /api/me": { body: operator }, [`GET ${overviewPath}`]: { body: usageOverview } });
    renderApp("/admin/usage");
    expect(await screen.findByRole("heading", { name: "Usage" })).toBeInTheDocument();
    const repos = await screen.findByRole("region", { name: "Repositories" });
    const rows = bodyRows(repos);
    expect(rows.map((r) => cells(r)[0])).toEqual(["main/acme/payments", "main/acme/widgets", "main/acme/oldremovedDownload result"]);
    expect(cells(rows[0])).toEqual(["main/acme/payments", "30", "900k", "0", "0", "200k", "0", "1.1M"]);
    // The old cards, Cached column and progress bars are gone; nothing has a style attribute.
    expect(document.querySelector(".stat, progress")).toBeNull();
    expect(document.querySelector("[style]")).toBeNull();
  });

  it("says how much of the total the Tests of knowledge sources used, and nothing without one", async () => {
    let tests = tok(12_000, 345);
    fakeApi({ "GET /api/me": { body: operator }, [`GET ${overviewPath}`]: () => ({ body: { ...usageOverview, tests } }) });
    const first = renderApp("/admin/usage");
    const totals = await screen.findByRole("region", { name: "Totals" });
    expect(within(totals).getByText("Knowledge base tests: 12.3k of these tokens")).toBeInTheDocument();
    // The total holds them already.
    expect(within(totals).getByText("2.1M")).toBeInTheDocument();
    first.unmount();
    tests = tok(0, 0);
    renderApp("/admin/usage");
    expect(await screen.findByRole("region", { name: "Totals" })).not.toHaveTextContent("Knowledge base tests");
  });

  it("heads the table Repository, Reviews, the 5 kinds and Total, with no split by key", async () => {
    fakeApi({ "GET /api/me": { body: operator }, [`GET ${overviewPath}`]: { body: usageOverview } });
    renderApp("/admin/usage");
    const repos = await screen.findByRole("region", { name: "Repositories" });
    expect(heads(repos)).toEqual(["Repository", "Reviews", "Input", "Cache read", "Cache write", "Output", "Reasoning", "Total"]);
    expect(screen.queryByText(/On global keys|On team keys/)).toBeNull();
  });

  it("puts the tabs Repositories, Models and API clients under the chart, Repositories first", async () => {
    fakeApi({ "GET /api/me": { body: operator }, [`GET ${overviewPath}`]: { body: usageOverview } });
    renderApp("/admin/usage");
    const tabs = within(await screen.findByRole("tablist")).getAllByRole("tab");
    expect(tabs.map((t) => [t.textContent, t.getAttribute("aria-selected")])).toEqual([
      ["Repositories", "true"],
      ["Models", "false"],
      ["API clients", "false"],
    ]);
    expect(within(screen.getByRole("tabpanel")).getByRole("region", { name: "Repositories" })).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "Models" })).toBeNull();
    // The tabs come after the chart.
    const chart = screen.getByRole("region", { name: "Tokens per day" });
    expect(chart.compareDocumentPosition(screen.getByRole("tablist")) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  it("lists each model with its provider and runs on the Models tab", async () => {
    fakeApi({ "GET /api/me": { body: operator }, [`GET ${overviewPath}`]: { body: usageOverview } });
    renderApp("/admin/usage");
    await userEvent.click(await screen.findByRole("tab", { name: "Models" }));
    expect(location().get("view")).toBe("models");
    const models = await screen.findByRole("region", { name: "Models" });
    expect(heads(models)).toEqual(["Model", "Provider", "Runs", "Input", "Cache read", "Cache write", "Output", "Reasoning", "Total"]);
    // A model with no provider shows a dash.
    expect(bodyRows(models).map((r) => cells(r).slice(0, 3))).toEqual([
      ["claude-sonnet", "anthropic", "30"],
      ["local", "—", "10"],
    ]);
    expect(screen.queryByRole("region", { name: "Repositories" })).toBeNull();
  });

  it("sorts the Provider column A to Z first, as text", async () => {
    fakeApi({ "GET /api/me": { body: operator }, [`GET ${overviewPath}`]: { body: usageOverview } });
    renderApp("/admin/usage?view=models");
    const models = await screen.findByRole("region", { name: "Models" });
    await userEvent.click(within(models).getByRole("button", { name: "Provider" }));
    expect(location().get("sort")).toBe("provider");
    expect(within(models).getByRole("columnheader", { name: /Provider/ })).toHaveAttribute("aria-sort", "ascending");
  });

  it("says no repository used tokens when the list is empty", async () => {
    fakeApi({ "GET /api/me": { body: operator }, [`GET ${overviewPath}`]: { body: { ...usageOverview, repositories: [] } } });
    renderApp("/admin/usage");
    const repos = await screen.findByRole("region", { name: "Repositories" });
    expect(within(repos).getByText("No repository used tokens in this period.")).toBeInTheDocument();
  });

  it("lists the API clients with their tenants under each, with no search or sort buttons", async () => {
    fakeApi({ "GET /api/me": { body: operator }, [`GET ${overviewPath}`]: { body: usageOverview } });
    renderApp("/admin/usage?view=clients");
    const clients = await screen.findByRole("region", { name: "API clients" });
    expect(heads(clients)).toEqual(["Client and tenants", "Reviews", "Input", "Cache read", "Cache write", "Output", "Reasoning", "Total"]);
    const rows = bodyRows(clients);
    // A client's row, then one row per tenant under it; "" is no tenant.
    expect(rows.map((r) => cells(r)[0])).toEqual(["fastgateway", "acme", "<img src=x onerror=alert(1)>", "(no tenant)", "docs-bot", "beta", "and 7 more tenants"]);
    expect(cells(rows[0])).toEqual(["fastgateway", "6", "50k", "0", "0", "10k", "0", "60k"]);
    expect(cells(rows[1])).toEqual(["acme", "4", "40k", "0", "0", "8k", "0", "48k"]);
    expect(within(clients).getByRole("link", { name: "fastgateway" })).toHaveAttribute("href", "/api-clients/fastgateway");
    // A tenant is text the caller wrote: shown as text, never as markup.
    expect(clients.querySelector("img")).toBeNull();
    expect(within(clients).queryByRole("group", { name: "Sort by" })).toBeNull();
    expect(within(clients).queryByRole("searchbox")).toBeNull();
  });

  it("orders the API clients by the kinds that are on", async () => {
    const clients = [usageOverview.clients[0], { ...usageOverview.clients[1], tokens: tok(5_000, 20_000) }];
    fakeApi({ "GET /api/me": { body: operator }, [`GET ${overviewPath}`]: { body: { ...usageOverview, clients } } });
    renderApp("/admin/usage?view=clients&kinds=out");
    const region = await screen.findByRole("region", { name: "API clients" });
    // All kinds: fastgateway 60k, docs-bot 25k. Output only: docs-bot 20k, fastgateway 10k.
    expect(heads(region)).toEqual(["Client and tenants", "Reviews", "Output", "Total"]);
    expect(bodyRows(region).map((r) => cells(r)[0])[0]).toBe("docs-bot");
    expect(cells(bodyRows(region)[0])).toEqual(["docs-bot", "2", "20k", "20k"]);
  });

  it("says so when no API client used anything", async () => {
    fakeApi({ "GET /api/me": { body: operator }, [`GET ${overviewPath}`]: { body: { ...usageOverview, clients: [] } } });
    renderApp("/admin/usage?view=clients");
    const clients = await screen.findByRole("region", { name: "API clients" });
    expect(within(clients).getByText("No usage in this period.")).toBeInTheDocument();
  });

  it("links a repository to its page with the period and the kinds", async () => {
    fakeApi({ "GET /api/me": { body: operator }, "GET /api/admin/usage?days=90": { body: { ...usageOverview, days: 90 } } });
    renderApp("/admin/usage?days=90&kinds=in,out");
    const repos = await screen.findByRole("region", { name: "Repositories" });
    expect(within(repos).getByRole("link", { name: "main/acme/payments" })).toHaveAttribute("href", "/admin/usage/main/acme/payments?days=90&kinds=in%2Cout");
    expect(heads(repos)).toEqual(["Repository", "Reviews", "Input", "Output", "Total"]);
    // The download follows the period, not the kinds.
    expect(download()).toHaveAttribute("href", "/api/admin/usage.csv?days=90");
    expect(download().tagName).toBe("A");
  });

  it("links a removed repository only to its own CSV", async () => {
    fakeApi({ "GET /api/me": { body: operator }, [`GET ${overviewPath}`]: { body: usageOverview } });
    renderApp("/admin/usage");
    const repos = await screen.findByRole("region", { name: "Repositories" });
    const off = within(repos).getByText("main/acme/old").closest("tr") as HTMLElement;
    expect(within(off).getByText("removed")).toBeInTheDocument();
    expect(within(off).queryByRole("link", { name: "main/acme/old" })).not.toBeInTheDocument();
    // Its name says whose result it is, so two removed rows do not share one name.
    expect(within(off).getByRole("link", { name: "Download result of main/acme/old" })).toHaveAttribute("href", "/api/admin/usage.csv?days=30&instance=main&project=acme%2Fold");
    // An active repository has its page, so no download on its row.
    const on = within(repos).getByRole("link", { name: "main/acme/payments" }).closest("tr") as HTMLElement;
    expect(within(on).queryByRole("link", { name: /Download result/ })).not.toBeInTheDocument();
  });

  it("says paused, linked to its page, for a paused repository", async () => {
    const paused = { ...usageOverview.repositories[0], project: "acme/tools", switchedOn: false, paused: true, reviews: 1 };
    fakeApi({
      "GET /api/me": { body: operator },
      [`GET ${overviewPath}`]: { body: { ...usageOverview, repositories: [...usageOverview.repositories, paused] } },
    });
    renderApp("/admin/usage");
    const repos = await screen.findByRole("region", { name: "Repositories" });
    const link = await within(repos).findByRole("link", { name: "main/acme/tools" });
    expect(link).toHaveAttribute("href", "/admin/usage/main/acme/tools");
    const row = link.closest("tr") as HTMLElement;
    expect(within(row).getByText("paused")).toHaveClass("pill", "grey");
    expect(within(row).queryByText("removed")).not.toBeInTheDocument();
  });

  it("reads another period when chosen, and keeps the kinds", async () => {
    const fake = fakeApi({
      "GET /api/me": { body: operator },
      [`GET ${overviewPath}`]: { body: usageOverview },
      "GET /api/admin/usage?days=7": { body: { ...usageOverview, days: 7, reviews: 5 } },
    });
    renderApp("/admin/usage?kinds=in,out");
    await screen.findByRole("region", { name: "Repositories" });
    await userEvent.selectOptions(screen.getByRole("combobox", { name: "Period" }), "Last 7 days");
    await vi.waitFor(() => expect(fake.find("GET", "/api/admin/usage?days=7")).toHaveLength(1));
    expect(location().get("days")).toBe("7");
    expect(location().get("kinds")).toBe("in,out");
    // The download follows the period.
    expect(download()).toHaveAttribute("href", "/api/admin/usage.csv?days=7");
  });

  it("reads chosen dates, and carries them to the download and the repositories", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(new Date("2026-12-17T12:00:00Z"));
    const datesPath = "/api/admin/usage?from=2026-11-01&to=2026-11-07";
    const fake = fakeApi({ "GET /api/me": { body: operator }, [`GET ${datesPath}`]: { body: { ...usageOverview, days: 7 } } });
    renderApp("/admin/usage?from=2026-11-01&to=2026-11-07");
    const repos = await screen.findByRole("region", { name: "Repositories" });
    expect(fake.find("GET", datesPath)).toHaveLength(1);
    expect(screen.getByText(/1 Nov to 7 Nov 2026/)).toBeInTheDocument();
    expect(download()).toHaveAttribute("href", "/api/admin/usage.csv?from=2026-11-01&to=2026-11-07");
    expect(within(repos).getByRole("link", { name: "main/acme/payments" })).toHaveAttribute("href", "/admin/usage/main/acme/payments?from=2026-11-01&to=2026-11-07");
  });

  it("says the period and that days start at midnight UTC", async () => {
    fakeApi({ "GET /api/me": { body: operator }, [`GET ${overviewPath}`]: { body: usageOverview } });
    renderApp("/admin/usage");
    expect(await screen.findByText("Where the model tokens went: the last 30 days. Days start at midnight UTC.")).toBeInTheDocument();
  });

  it("shows Not found to a user and never asks for the usage", async () => {
    const fake = fakeApi({ "GET /api/me": { body: viewer }, [`GET ${overviewPath}`]: { body: usageOverview } });
    renderApp("/admin/usage");
    expect(await screen.findByRole("heading", { name: "Not found" })).toBeInTheDocument();
    expect(fake.calls.filter((c) => c.url.startsWith("/api/admin/usage"))).toHaveLength(0);
  });

  it("shows the error when the usage can't be read", async () => {
    fakeApi({ "GET /api/me": { body: operator }, [`GET ${overviewPath}`]: { status: 500, body: { error: "could not read the usage" } } });
    renderApp("/admin/usage");
    expect(await screen.findByRole("alert")).toHaveTextContent("could not read the usage");
  });

  it("is in the admin menu and on the admin home", async () => {
    fakeApi({ "GET /api/me": { body: operator }, [`GET ${overviewPath}`]: { body: usageOverview } });
    const { unmount } = renderApp("/admin/usage");
    const nav = await screen.findByRole("navigation", { name: "Main" });
    expect(within(nav).getByRole("link", { name: /Usage/ })).toHaveAttribute("href", "/admin/usage");
    unmount();
    fakeApi({ "GET /api/me": { body: operator } });
    renderApp("/admin");
    const home = await screen.findByRole("region", { name: "Admin pages" });
    expect(within(home).getByRole("link", { name: "Usage" })).toHaveAttribute("href", "/admin/usage");
    expect(within(home).getByText("Where model tokens go.")).toBeInTheDocument();
  });
});

describe("Usage of a repository", () => {
  const page = "/admin/usage/main/acme/payments";
  const routes = (body: object = usageRepository) => ({ "GET /api/me": { body: operator }, [`GET ${repoPath}`]: { body: { ...usageRepository, ...body } } });
  // header is the page's header, where the links to the repository are.
  const header = async () => (await screen.findByRole("heading", { level: 1, name: "acme/payments" })).closest(".top") as HTMLElement;
  const mrs = () => screen.findByRole("region", { name: "Merge requests" });
  const firstMR = usageRepository.mergeRequests[0];

  it("has the tabs Merge requests, Skills, Models and Waste and cost, Merge requests first", async () => {
    fakeApi(routes());
    renderApp(page);
    const tabs = within(await screen.findByRole("tablist")).getAllByRole("tab");
    expect(tabs.map((t) => [t.textContent, t.getAttribute("aria-selected")])).toEqual([
      ["Merge requests", "true"],
      ["Skills", "false"],
      ["Models", "false"],
      ["Waste and cost", "false"],
    ]);
    expect(within(screen.getByRole("tabpanel")).getByRole("region", { name: "Merge requests" })).toBeInTheDocument();
    for (const [name, view, region] of [
      ["Skills", "skills", "Skills"],
      ["Models", "models", "Models"],
      ["Waste and cost", "cost", "Cost per review"],
    ]) {
      await userEvent.click(screen.getByRole("tab", { name }));
      expect(location().get("view")).toBe(view);
      expect(await within(screen.getByRole("tabpanel")).findByRole("region", { name: region })).toBeInTheDocument();
    }
    expect(screen.getByRole("region", { name: "Wasted" })).toBeInTheDocument();
    expect(document.querySelector("[style], progress, .stat")).toBeNull();
  });

  it("links the header to the repository page and to GitLab", async () => {
    fakeApi(routes());
    renderApp(page);
    const top = await header();
    expect(within(top).getByRole("link", { name: "Repository page" })).toHaveAttribute("href", "/repos/main/acme/payments");
    expect(await within(top).findByRole("link", { name: "Open in GitLab ↗" })).toHaveAttribute("href", "https://gitlab.example.com/acme/payments");
  });

  it("has no GitLab link when the address is unknown", async () => {
    fakeApi(routes({ webURL: "" }));
    renderApp(page);
    await mrs();
    const top = await header();
    expect(within(top).getByRole("link", { name: "Repository page" })).toBeInTheDocument();
    expect(within(top).queryByRole("link", { name: /Open in/ })).toBeNull();
  });

  it("says GitHub and #77 for a GitHub repository", async () => {
    const mergeRequests = usageRepository.mergeRequests.map((m) => ({ ...m, webURL: `https://github.com/acme/payments/pull/${m.iid}` }));
    fakeApi(routes({ platform: "github", webURL: "https://github.com/acme/payments", mergeRequests }));
    renderApp(page);
    const region = await mrs();
    expect(within(await header()).getByRole("link", { name: "Open in GitHub ↗" })).toHaveAttribute("href", "https://github.com/acme/payments");
    expect(within(region).getByRole("link", { name: "#77 Fix the ledger" })).toHaveAttribute("href", "/reviews/main/acme/payments/77");
    expect(within(region).getByRole("link", { name: "Open #77 in GitHub" })).toHaveAttribute("href", "https://github.com/acme/payments/pull/77");
  });

  it("goes back to Usage with the period and the kinds", async () => {
    fakeApi({ "GET /api/me": { body: operator }, "GET /api/repositories/main/acme/payments/usage?days=90": { body: { ...usageRepository, days: 90 } } });
    renderApp(`${page}?days=90&kinds=in`);
    const crumbs = await screen.findByRole("navigation", { name: "Breadcrumb" });
    expect(within(crumbs).getByRole("link", { name: "Usage" })).toHaveAttribute("href", "/admin/usage?days=90&kinds=in");
  });

  it("adds up the days for the total, and says the split by key is of all token kinds", async () => {
    const daily = [
      { day: "2026-11-06", tokens: tok(600_000, 150_000) },
      { day: "2026-11-07", tokens: tok(300_000, 50_000, { cacheRead: 0, cacheWrite: 0, reasoning: 0, unknown: 3 }) },
    ];
    fakeApi(routes({ daily }));
    renderApp(`${page}?kinds=in`);
    const totals = await screen.findByRole("region", { name: "Totals" });
    // Input only: 900k of the 1.1M of all kinds.
    expect(totals).toHaveTextContent("900kof 1.1M tokens · 1 of 5 kinds · 6 reviews");
    expect(within(totals).getByText("cache and reasoning unknown for 3 skill runs")).toBeInTheDocument();
    expect(within(totals).getByText("Tokens on global keys: 800k · on team keys: 300k (all token kinds)")).toBeInTheDocument();
  });

  it("links a merge request to its review page, and apart from it to GitLab", async () => {
    fakeApi(routes());
    renderApp(page);
    const region = await mrs();
    expect(within(region).getByRole("link", { name: "!77 Fix the ledger" })).toHaveAttribute("href", "/reviews/main/acme/payments/77");
    expect(within(region).getByRole("link", { name: "Open !77 in GitLab" })).toHaveAttribute("href", firstMR.webURL);
    // A title is text, never markup.
    expect(within(region).getByRole("link", { name: "!78 <img src=x onerror=alert(1)>" })).toHaveAttribute("href", "/reviews/main/acme/payments/78");
    expect(document.querySelector("img")).toBeNull();
  });

  it("links the number alone with no title, and has no outside link with no safe address", async () => {
    fakeApi(routes({ mergeRequests: [{ ...firstMR, title: "", webURL: "javascript:alert(1)" }] }));
    renderApp(page);
    const region = await mrs();
    expect(within(region).getByRole("link", { name: "!77" })).toHaveAttribute("href", "/reviews/main/acme/payments/77");
    expect(within(region).getAllByRole("link")).toHaveLength(1);
    expect(region.querySelector('a[href^="javascript"]')).toBeNull();
  });

  it("shows one model by name, none as a dash, and two as 2 models with the names in the hover text", async () => {
    const two = [
      { provider: "anthropic", model: "claude-sonnet" },
      { provider: "openrouter", model: "claude-sonnet" },
    ];
    const mergeRequests = [firstMR, usageRepository.mergeRequests[1], { ...firstMR, iid: 79, title: "Two", models: two }];
    fakeApi(routes({ mergeRequests }));
    renderApp(page);
    const region = await mrs();
    const models = (name: string) => cells(within(region).getByRole("link", { name }).closest("tr") as HTMLElement)[1];
    expect(models("!77 Fix the ledger")).toBe("anthropic / claude-sonnet");
    expect(models("!78 <img src=x onerror=alert(1)>")).toBe("—");
    const both = "anthropic / claude-sonnet, openrouter / claude-sonnet";
    expect(within(region).getByTitle(both)).toHaveTextContent(/^2 models$/);
    expect(within(region).getByRole("group", { name: `2 models: ${both}` })).toBe(within(region).getByTitle(both));
  });

  it("finds a merge request by its number and by its title", async () => {
    fakeApi(routes());
    const { unmount } = renderApp(`${page}?q=77`);
    let region = await mrs();
    expect(bodyRows(region).map((r) => cells(r)[0])).toEqual(["!77 Fix the ledger↗"]);
    unmount();
    fakeApi(routes());
    renderApp(`${page}?q=LEDGER`);
    region = await mrs();
    expect(bodyRows(region).map((r) => cells(r)[0])).toEqual(["!77 Fix the ledger↗"]);
    expect(within(region).getByRole("searchbox", { name: "Search merge requests" })).toHaveValue("LEDGER");
  });

  it("says when the list of merge requests was cut", async () => {
    fakeApi(routes({ moreMergeRequests: true }));
    renderApp(page);
    expect(await within(await mrs()).findByText("Only the 1,000 merge requests with the most tokens are listed.")).toBeInTheDocument();
  });

  it("has no word of a cut list when it is whole", async () => {
    fakeApi(routes());
    renderApp(page);
    await mrs();
    expect(screen.queryByText(/Only the 1,000/)).toBeNull();
  });

  it("filters the Wasted table by kind, and keeps the cost per review whole", async () => {
    fakeApi(routes());
    renderApp(`${page}?view=cost&kinds=out`);
    const wasted = await screen.findByRole("region", { name: "Wasted" });
    expect(heads(wasted)).toEqual(["Kind", "Output", "Total"]);
    expect(cells(bodyRows(wasted)[0])).toEqual(["Failed skills", "5k", "5k"]);
    expect(cells(bodyRows(wasted)[1])).toEqual(["Re-runs someone asked for (2)", "10k", "10k"]);
    expect(wasted).toHaveTextContent("in both");
    expect(wasted).toHaveTextContent("1 review without a result");
    expect(wasted).toHaveTextContent("3 superseded");
    const cost = screen.getByRole("region", { name: "Cost per review" });
    expect(within(cost).getByText("all token kinds")).toBeInTheDocument();
    expect(within(cost).getByText("Full review median").nextElementSibling).toHaveTextContent("120k");
    expect(within(cost).getByText("Incremental review median").nextElementSibling).toHaveTextContent("—");
    expect(within(cost).getByRole("link", { name: "!77" })).toHaveAttribute("href", "/reviews/main/acme/payments/77");
    expect(cost).toHaveTextContent("450k");
  });

  it("counts failed runs for skills only, since a model has none to count", async () => {
    fakeApi(routes());
    renderApp(`${page}?view=skills`);
    const skills = await screen.findByRole("region", { name: "Skills" });
    expect(heads(skills).slice(0, 3)).toEqual(["Skill", "Runs", "Failed"]);
    expect(cells(bodyRows(skills)[0]).slice(0, 3)).toEqual(["security", "12", "1"]);
    await userEvent.click(screen.getByRole("tab", { name: "Models" }));
    const models = await screen.findByRole("region", { name: "Models" });
    expect(heads(models).slice(0, 3)).toEqual(["Model", "Provider", "Runs"]);
    expect(within(models).queryByRole("columnheader", { name: "Failed" })).toBeNull();
  });

  it("lists the lookup in the knowledge base like any other skill", async () => {
    const lookup = { provider: "", name: "knowledge-lookup", tokens: tok(8_000, 214), runs: 3, failed: 0 };
    fakeApi(routes({ skills: [...usageRepository.skills, lookup] }));
    renderApp(`${page}?view=skills`);
    const skills = await screen.findByRole("region", { name: "Skills" });
    expect(cells(bodyRows(skills)[2])).toEqual(["knowledge-lookup", "3", "0", "8k", "0", "0", "214", "0", "8.2k"]);
  });

  it("shows a provider or model as text, never as HTML", async () => {
    fakeApi(
      routes({
        mergeRequests: [{ ...firstMR, models: [{ provider: "<img src=x onerror=alert(1)>", model: "<b>m</b>" }] }],
        models: [{ ...usageRepository.models[0], provider: "<img src=y onerror=alert(2)>", name: "<i>n</i>" }],
      }),
    );
    renderApp(page);
    expect(await screen.findByText("<img src=x onerror=alert(1)> / <b>m</b>")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("tab", { name: "Models" }));
    expect(await screen.findByText("<img src=y onerror=alert(2)>")).toBeInTheDocument();
    expect(screen.getByText("<i>n</i>")).toBeInTheDocument();
    expect(document.querySelector("img, b")).toBeNull();
    expect([...document.querySelectorAll("i")].filter((el) => el.textContent !== "")).toEqual([]);
  });

  it("lists one model name under two providers as two rows, each with its provider", async () => {
    const error = vi.spyOn(console, "error").mockImplementation(() => undefined);
    fakeApi(
      routes({
        models: [
          { provider: "anthropic", name: "claude-sonnet", tokens: { ...usageRepository.models[0].tokens }, runs: 21, failed: 0 },
          { provider: "openrouter", name: "claude-sonnet", tokens: { ...usageRepository.models[0].tokens, in: 5_000, out: 1_000 }, runs: 4, failed: 0 },
        ],
      }),
    );
    renderApp(`${page}?view=models`);
    const models = await screen.findByRole("region", { name: "Models" });
    expect(bodyRows(models).map((r) => cells(r).slice(0, 3))).toEqual([
      ["claude-sonnet", "anthropic", "21"],
      ["claude-sonnet", "openrouter", "4"],
    ]);
    // Two rows with one key would make React warn.
    expect(error).not.toHaveBeenCalled();
    error.mockRestore();
  });

  it("reads another period, and offers this repository's CSV", async () => {
    const fake = fakeApi({
      ...routes(),
      "GET /api/repositories/main/acme/payments/usage?days=7": { body: { ...usageRepository, days: 7 } },
    });
    renderApp(`${page}?kinds=in`);
    const csv = within(await header()).getByRole("link", { name: "Download result" });
    expect(csv).toHaveAttribute("href", "/api/admin/usage.csv?days=30&instance=main&project=acme%2Fpayments");
    await userEvent.selectOptions(screen.getByRole("combobox", { name: "Period" }), "Last 7 days");
    await vi.waitFor(() => expect(fake.find("GET", "/api/repositories/main/acme/payments/usage?days=7")).toHaveLength(1));
    expect(location().get("kinds")).toBe("in");
    expect(csv).toHaveAttribute("href", "/api/admin/usage.csv?days=7&instance=main&project=acme%2Fpayments");
  });

  it("shows Not found for a repository without usage pages", async () => {
    fakeApi({ "GET /api/me": { body: operator } });
    renderApp("/admin/usage/main/acme/old");
    expect(await screen.findByRole("heading", { name: "Not found" })).toBeInTheDocument();
  });

  it("shows Not found to a user and never asks for the usage", async () => {
    const fake = fakeApi({ "GET /api/me": { body: viewer }, [`GET ${repoPath}`]: { body: usageRepository } });
    renderApp(page);
    expect(await screen.findByRole("heading", { name: "Not found" })).toBeInTheDocument();
    expect(fake.calls.filter((c) => c.url.includes("/usage"))).toHaveLength(0);
  });

  it("shows the error when the usage can't be read", async () => {
    fakeApi({ "GET /api/me": { body: operator }, [`GET ${repoPath}`]: { status: 500, body: { error: "could not read the usage" } } });
    renderApp(page);
    expect(await screen.findByRole("alert")).toHaveTextContent("could not read the usage");
  });
});
