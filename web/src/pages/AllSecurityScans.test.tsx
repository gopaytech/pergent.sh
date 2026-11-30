import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";

import { fakeApi } from "../test/fakeApi";
import { repoPayments, repoWidgets, securityScanList, securityScanListFull, securityScanListScoped, viewer } from "../test/fixtures";
import { renderApp } from "../test/render";

afterEach(() => vi.unstubAllGlobals());

// repoPayments is owned by team 1 ("payments"); repoWidgets has no owner.
const base = {
  "GET /api/me": { body: viewer },
  "GET /api/repositories": { body: [repoPayments, repoWidgets] },
};

// row is the table row of the scan whose link is name.
const row = (scope: HTMLElement, name: string) => within(scope).getByRole("link", { name }).closest("tr") as HTMLElement;

describe("Security scans", () => {
  it("lists scans with Full or the category labels", async () => {
    fakeApi({ ...base, "GET /api/security-scans?days=90": { body: securityScanList } });
    renderApp("/security-scans");
    expect(await screen.findByRole("heading", { name: "Security scans" })).toBeInTheDocument();
    expect(screen.getByText("Every security scan of the repositories you can see, newest first")).toBeInTheDocument();
    const list = await screen.findByRole("region", { name: "Security scan list" });
    expect(within(list).getAllByRole("columnheader").map((h) => h.textContent)).toEqual([
      "Repository",
      "State",
      "Mode",
      "Categories",
      "Tokens",
      "Open findings",
      "Started by",
      "When",
    ]);

    const scoped = row(list, "acme/payments #5");
    const cells = within(scoped).getAllByRole("cell");
    expect(within(cells[1]).getByText("Complete")).toHaveClass("pill", "ok");
    expect(cells[2]).toHaveTextContent(/^Continue$/);
    expect(cells[3]).toHaveTextContent(/^Injection, Web and auth$/);
    expect(cells[4]).toHaveTextContent(/^5k$/);
    expect(cells[5]).toHaveTextContent(/^C 0 · H 1 · M 2 · L 0$/);
    expect(cells[6]).toHaveTextContent(/^alice \(gitlab main\)$/);
    expect(cells[7].querySelector("time")).toHaveAttribute("datetime", securityScanListScoped.scan.queuedAt);

    const full = within(row(list, "acme/widgets #7")).getAllByRole("cell");
    expect(full[2]).toHaveTextContent(/^Fresh$/);
    expect(full[3]).toHaveTextContent(/^Full$/);
    expect(full[5]).toHaveTextContent(/^C 1 · H 0 · M 0 · L 3$/);
    expect(screen.queryByRole("button", { name: "Load more" })).not.toBeInTheDocument();
  });

  it("shows no tokens for a scan without usage", async () => {
    const noUsage = { ...securityScanListFull, scan: { ...securityScanListFull.scan, tokens: null } };
    fakeApi({ ...base, "GET /api/security-scans?days=90": { body: { items: [noUsage], nextCursor: "" } } });
    renderApp("/security-scans");
    const list = await screen.findByRole("region", { name: "Security scan list" });
    expect(within(row(list, "acme/widgets #7")).getAllByRole("cell")[4]).toBeEmptyDOMElement();
  });

  it("a row opens the scan on its repository's Security tab", async () => {
    fakeApi({ ...base, "GET /api/security-scans?days=90": { body: securityScanList } });
    renderApp("/security-scans");
    const list = await screen.findByRole("region", { name: "Security scan list" });
    expect(within(list).getByRole("link", { name: "acme/payments #5" })).toHaveAttribute(
      "href",
      `/repos/main/acme/payments?tab=security&scan=${securityScanListScoped.scan.id}`,
    );
    expect(within(list).getByRole("link", { name: "acme/widgets #7" })).toHaveAttribute(
      "href",
      `/repos/main/acme/widgets?tab=security&scan=${securityScanListFull.scan.id}`,
    );
  });

  it("the filters live in the address and reach the API", async () => {
    const page = (items = securityScanList.items) => ({ body: { items, nextCursor: "" } });
    const fake = fakeApi({
      ...base,
      "GET /api/security-scans?days=90": page(),
      "GET /api/security-scans?state=partial&days=90": page([]),
      "GET /api/security-scans?state=partial&project=acme%2Fwidgets&days=90": page([]),
      "GET /api/security-scans?state=partial&project=acme%2Fwidgets&days=30": page([]),
      "GET /api/security-scans?state=partial&days=30&team=1": page([]),
    });
    const first = renderApp("/security-scans");
    await screen.findByRole("link", { name: "acme/payments #5" });

    const state = screen.getByRole("combobox", { name: "State" });
    expect(within(state).getAllByRole("option").map((o) => o.textContent)).toEqual(["Any state", "Queued", "Running", "Complete", "Partial", "Failed"]);
    const time = screen.getByRole("combobox", { name: "Time" });
    expect(within(time).getAllByRole("option").map((o) => o.textContent)).toEqual(["Last 7 days", "Last 30 days", "Last 90 days", "Last year"]);
    expect(time).toHaveValue("90");

    await userEvent.selectOptions(state, "partial");
    await waitFor(() => expect(fake.find("GET", "/api/security-scans?state=partial&days=90")).toHaveLength(1));
    expect(screen.getByTestId("location")).toHaveTextContent(/^\/security-scans\?state=partial$/);

    await userEvent.selectOptions(await screen.findByRole("combobox", { name: "Repository" }), "acme/widgets");
    await waitFor(() => expect(fake.find("GET", "/api/security-scans?state=partial&project=acme%2Fwidgets&days=90")).toHaveLength(1));

    await userEvent.selectOptions(screen.getByRole("combobox", { name: "Time" }), "30");
    await waitFor(() => expect(fake.find("GET", "/api/security-scans?state=partial&project=acme%2Fwidgets&days=30")).toHaveLength(1));
    expect(screen.getByTestId("location")).toHaveTextContent(/^\/security-scans\?project=acme%2Fwidgets&state=partial&days=30$/);

    // The payments team does not own acme/widgets: the team change drops it.
    const team = screen.getByRole("combobox", { name: "Team" });
    expect(within(team).getAllByRole("option").map((o) => o.textContent)).toEqual(["All teams", "No owner", "payments"]);
    await userEvent.selectOptions(team, "payments");
    await waitFor(() => expect(fake.find("GET", "/api/security-scans?state=partial&days=30&team=1")).toHaveLength(1));
    expect(screen.getByRole("combobox", { name: "Repository" })).toHaveValue("");
    expect(within(screen.getByRole("combobox", { name: "Repository" })).getAllByRole("option").map((o) => o.textContent)).toEqual([
      "All repositories",
      "acme/payments",
    ]);
    expect(screen.getByTestId("location")).toHaveTextContent(/^\/security-scans\?state=partial&days=30&team=1$/);
    first.unmount();

    // A team that owns nothing in the list counts as All teams: no team is sent.
    const again = fakeApi({ ...base, "GET /api/security-scans?days=90": page() });
    renderApp("/security-scans?team=99");
    await screen.findByRole("link", { name: "acme/payments #5" });
    expect(screen.getByRole("combobox", { name: "Team" })).toHaveValue("");
    expect(again.find("GET", "/api/security-scans?days=90")).toHaveLength(1);
    expect(again.calls.filter((c) => c.url.startsWith("/api/security-scans")).map((c) => c.url)).toEqual(["/api/security-scans?days=90"]);
  });

  it("Load more uses the cursor", async () => {
    fakeApi({
      ...base,
      "GET /api/security-scans?days=90": { body: { items: [securityScanListScoped], nextCursor: "abc" } },
      "GET /api/security-scans?days=90&cursor=abc": { body: { items: [securityScanListFull], nextCursor: "" } },
    });
    renderApp("/security-scans");
    await userEvent.click(await screen.findByRole("button", { name: "Load more" }));
    expect(await screen.findByRole("link", { name: "acme/widgets #7" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "acme/payments #5" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Load more" })).not.toBeInTheDocument();
  });

  it("clear the filters when nothing matches", async () => {
    fakeApi({
      ...base,
      "GET /api/security-scans?state=failed&days=90": { body: { items: [], nextCursor: "" } },
      "GET /api/security-scans?days=90": { body: securityScanList },
    });
    renderApp("/security-scans?state=failed");
    expect(await screen.findByText(/No scans match these filters\./)).toBeInTheDocument();
    const clear = screen.getByRole("link", { name: "Clear the filters" });
    expect(clear).toHaveAttribute("href", "/security-scans");
    await userEvent.click(clear);
    expect(await screen.findByRole("link", { name: "acme/payments #5" })).toBeInTheDocument();
    expect(screen.getByTestId("location")).toHaveTextContent(/^\/security-scans$/);
  });
});
