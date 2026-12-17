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
  const routes = () => ({ "GET /api/me": { body: operator }, [`GET ${repoPath}`]: { body: usageRepository } });

  it("has a section for skills, merge requests, models, days, waste and cost per review", async () => {
    fakeApi(routes());
    renderApp("/admin/usage/main/acme/payments");
    expect(await screen.findByRole("heading", { name: "acme/payments" })).toBeInTheDocument();
    for (const name of ["Skills", "Merge requests", "Models", "Daily", "Wasted", "Cost per review"]) {
      expect(await screen.findByRole("heading", { level: 2, name })).toBeInTheDocument();
    }
  });

  it("splits the tokens by global and team keys", async () => {
    fakeApi(routes());
    renderApp("/admin/usage/main/acme/payments");
    expect(await screen.findByText("Tokens on global keys: 800k · on team keys: 300k")).toBeInTheDocument();
  });

  it("shows a merge request title as text and links to the merge request", async () => {
    fakeApi(routes());
    renderApp("/admin/usage/main/acme/payments");
    const title = "<img src=x onerror=alert(1)>";
    expect(await screen.findByText(title)).toBeInTheDocument();
    expect(document.querySelector("img")).toBeNull();
    expect(screen.getByRole("link", { name: "Fix the ledger" })).toHaveAttribute("href", "https://gitlab.example.com/acme/payments/-/merge_requests/77");
  });

  it("links a merge request's number to its review page", async () => {
    fakeApi(routes());
    renderApp("/admin/usage/main/acme/payments");
    const mrs = await screen.findByRole("region", { name: "Merge requests" });
    expect(within(mrs).getByRole("link", { name: "77" })).toHaveAttribute("href", "/reviews/main/acme/payments/77");
    expect(within(mrs).getByRole("link", { name: "78" })).toHaveAttribute("href", "/reviews/main/acme/payments/78");
  });

  it("counts failed runs for skills only, since a model has none to count", async () => {
    fakeApi(routes());
    renderApp("/admin/usage/main/acme/payments");
    const skills = await screen.findByRole("region", { name: "Skills" });
    const models = screen.getByRole("region", { name: "Models" });
    expect(within(skills).getByRole("columnheader", { name: "Failed" })).toBeInTheDocument();
    expect(within(models).queryByRole("columnheader", { name: "Failed" })).toBeNull();
    // The model's row keeps its runs and tokens.
    expect(within(models).getByText("claude-sonnet").closest("tr")).toHaveTextContent("21");
  });

  it("shows the models of each merge request as provider / model, the name alone without a provider", async () => {
    fakeApi({
      "GET /api/me": { body: operator },
      [`GET ${repoPath}`]: {
        body: {
          ...usageRepository,
          mergeRequests: [
            {
              ...usageRepository.mergeRequests[0],
              models: [
                { provider: "anthropic", model: "claude-sonnet" },
                { provider: "openrouter", model: "claude-sonnet" },
              ],
            },
            { ...usageRepository.mergeRequests[1], models: [{ provider: "", model: "old-model" }] },
          ],
        },
      },
    });
    renderApp("/admin/usage/main/acme/payments");
    const mrs = await screen.findByRole("region", { name: "Merge requests" });
    const first = within(mrs).getByRole("link", { name: "77" }).closest("tr") as HTMLElement;
    expect(first).toHaveTextContent("anthropic / claude-sonnet");
    expect(first).toHaveTextContent("openrouter / claude-sonnet");
    const second = within(mrs).getByRole("link", { name: "78" }).closest("tr") as HTMLElement;
    expect(second).toHaveTextContent("old-model");
    expect(second).not.toHaveTextContent(" / old-model");
  });

  it("shows a merge request that ran on no recorded model with no models", async () => {
    fakeApi(routes());
    renderApp("/admin/usage/main/acme/payments");
    const mrs = await screen.findByRole("region", { name: "Merge requests" });
    expect(within(mrs).getByRole("link", { name: "78" }).closest("tr")).not.toHaveTextContent("claude");
  });

  it("shows a provider or model as text, never as HTML", async () => {
    fakeApi({
      "GET /api/me": { body: operator },
      [`GET ${repoPath}`]: {
        body: {
          ...usageRepository,
          mergeRequests: [{ ...usageRepository.mergeRequests[0], models: [{ provider: "<img src=x onerror=alert(1)>", model: "<b>m</b>" }] }],
          models: [{ ...usageRepository.models[0], provider: "<img src=y onerror=alert(2)>", name: "<i>n</i>" }],
        },
      },
    });
    renderApp("/admin/usage/main/acme/payments");
    expect(await screen.findByText(/<img src=x onerror=alert\(1\)> \/ <b>m<\/b>/)).toBeInTheDocument();
    expect(screen.getByText("<img src=y onerror=alert(2)>")).toBeInTheDocument();
    expect(document.querySelector("img, i")).toBeNull();
  });

  it("lists one model name under two providers as two rows, each with its provider", async () => {
    const error = vi.spyOn(console, "error").mockImplementation(() => undefined);
    fakeApi({
      "GET /api/me": { body: operator },
      [`GET ${repoPath}`]: {
        body: {
          ...usageRepository,
          models: [
            { provider: "anthropic", name: "claude-sonnet", tokens: { ...usageRepository.models[0].tokens }, runs: 21, failed: 0 },
            { provider: "openrouter", name: "claude-sonnet", tokens: { ...usageRepository.models[0].tokens, in: 5_000, out: 1_000 }, runs: 4, failed: 0 },
          ],
        },
      },
    });
    renderApp("/admin/usage/main/acme/payments");
    const models = await screen.findByRole("region", { name: "Models" });
    expect(within(models).getByRole("columnheader", { name: "Provider" })).toBeInTheDocument();
    const rows = within(models).getAllByRole("row").slice(1);
    expect(rows).toHaveLength(2);
    expect(rows[0]).toHaveTextContent("anthropic");
    expect(rows[0]).toHaveTextContent("claude-sonnet");
    expect(rows[0]).toHaveTextContent("21");
    expect(rows[1]).toHaveTextContent("openrouter");
    expect(rows[1]).toHaveTextContent("claude-sonnet");
    expect(rows[1]).toHaveTextContent("4");
    // Two rows with one key would make React warn.
    expect(error).not.toHaveBeenCalled();
    error.mockRestore();
  });

  it("says unknown cache counts are unknown for the skill runs, and shows no percent for them", async () => {
    fakeApi(routes());
    renderApp("/admin/usage/main/acme/payments");
    const security = (await screen.findByText("security")).closest("tr") as HTMLElement;
    expect(within(security).getByRole("group", { name: /unknown for 3 skill runs/ })).toBeInTheDocument();
    expect(within(security).getAllByRole("cell").at(-1)).toHaveTextContent("—");
    // Reported counts show as they are: 7k of 408k is 2%.
    const style = screen.getByText("style").closest("tr") as HTMLElement;
    expect(within(style).getByRole("group", { name: /510k total: input 400k · cache read 7k · cache write 1k · output 100k · reasoning 2k/ })).toBeInTheDocument();
    expect(within(style).queryByRole("group", { name: /unknown/ })).toBeNull();
    expect(within(style).getAllByRole("cell").at(-1)).toHaveTextContent("2%");
  });

  it("shows failed and re-run tokens as separate lines, never added", async () => {
    fakeApi(routes());
    renderApp("/admin/usage/main/acme/payments");
    const wasted = await screen.findByRole("region", { name: "Wasted" });
    const failed = within(wasted).getByText("Failed skills").closest("tr") as HTMLElement;
    const reruns = within(wasted).getByText(/Re-runs someone asked for/).closest("tr") as HTMLElement;
    expect(failed).toHaveTextContent("45k");
    expect(reruns).toHaveTextContent("100k");
    expect(reruns).toHaveTextContent("2");
    expect(wasted).not.toHaveTextContent("145k");
    expect(wasted).toHaveTextContent("in both");
    expect(wasted).toHaveTextContent("1 review without a result");
    expect(wasted).toHaveTextContent("3 superseded");
  });

  it("shows a dash for a median with no reviews of that kind", async () => {
    fakeApi(routes());
    renderApp("/admin/usage/main/acme/payments");
    const cost = await screen.findByRole("region", { name: "Cost per review" });
    expect(within(cost).getByText("Full review median").nextElementSibling).toHaveTextContent("120k");
    expect(within(cost).getByText("Incremental review median").nextElementSibling).toHaveTextContent("—");
  });

  it("links an outlier to its review page", async () => {
    fakeApi(routes());
    renderApp("/admin/usage/main/acme/payments");
    const cost = await screen.findByRole("region", { name: "Cost per review" });
    expect(within(cost).getByRole("link", { name: /77/ })).toHaveAttribute("href", "/reviews/main/acme/payments/77");
    expect(cost).toHaveTextContent("450k");
  });

  it("reads another period, and offers this repository's CSV", async () => {
    const fake = fakeApi({
      ...routes(),
      "GET /api/repositories/main/acme/payments/usage?days=7": { body: { ...usageRepository, days: 7 } },
    });
    renderApp("/admin/usage/main/acme/payments");
    expect(await screen.findByRole("link", { name: "Download result" })).toHaveAttribute("href", "/api/admin/usage.csv?days=30&instance=main&project=acme%2Fpayments");
    await userEvent.selectOptions(screen.getByRole("combobox", { name: "Period" }), "Last 7 days");
    await vi.waitFor(() => expect(fake.find("GET", "/api/repositories/main/acme/payments/usage?days=7")).toHaveLength(1));
  });

  it("shows Not found for a repository without usage pages", async () => {
    fakeApi({ "GET /api/me": { body: operator } });
    renderApp("/admin/usage/main/acme/old");
    expect(await screen.findByRole("heading", { name: "Not found" })).toBeInTheDocument();
  });

  it("shows Not found to a user and never asks for the usage", async () => {
    const fake = fakeApi({ "GET /api/me": { body: viewer }, [`GET ${repoPath}`]: { body: usageRepository } });
    renderApp("/admin/usage/main/acme/payments");
    expect(await screen.findByRole("heading", { name: "Not found" })).toBeInTheDocument();
    expect(fake.calls.filter((c) => c.url.includes("/usage"))).toHaveLength(0);
  });

  it("shows the error when the usage can't be read", async () => {
    fakeApi({ "GET /api/me": { body: operator }, [`GET ${repoPath}`]: { status: 500, body: { error: "could not read the usage" } } });
    renderApp("/admin/usage/main/acme/payments");
    expect(await screen.findByRole("alert")).toHaveTextContent("could not read the usage");
  });
});
