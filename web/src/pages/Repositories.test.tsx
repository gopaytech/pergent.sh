import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";

import { fakeApi } from "../test/fakeApi";
import { instanceGitLab, maintainer, operator, ssoAdmin, repoDetail, repoPayments, repoToolsPaused, repoWidgets, viewer } from "../test/fixtures";
import { renderApp } from "../test/render";

afterEach(() => vi.unstubAllGlobals());

describe("Repositories", () => {
  it("lists the repositories with platform, source, last 7 days and health", async () => {
    fakeApi({ "GET /api/me": { body: viewer }, "GET /api/repositories": { body: [repoPayments, repoWidgets] } });
    renderApp("/repos");
    expect(await screen.findByRole("heading", { name: "Repositories" })).toBeInTheDocument();
    const payments = (await screen.findByRole("link", { name: "acme/payments" })).closest("tr") as HTMLElement;
    expect(within(payments).getByRole("link", { name: "acme/payments" })).toHaveAttribute("href", "/repos/main/acme/payments");
    expect(payments).toHaveTextContent("GitLab");
    expect(payments).toHaveTextContent("40");
    expect(payments).toHaveTextContent("31");
    expect(within(payments).getByText("Needs attention")).toHaveClass("pill", "warn");
    const widgets = screen.getByRole("link", { name: "acme/widgets" }).closest("tr") as HTMLElement;
    expect(within(widgets).getByText("managed by config")).toBeInTheDocument();
    expect(within(widgets).getByText("OK")).toHaveClass("pill", "ok");
    // Developers can't switch anything.
    expect(screen.queryByRole("link", { name: "+ Add repository" })).not.toBeInTheDocument();
    expect(screen.queryByRole("switch")).not.toBeInTheDocument();
  });

  it("shows + Add repository to a maintainer of an onboarding instance, and not to a viewer", async () => {
    fakeApi({ "GET /api/me": { body: maintainer }, "GET /api/repositories": { body: [repoWidgets] } });
    const first = renderApp("/repos");
    expect(await screen.findByRole("link", { name: "+ Add repository" })).toHaveAttribute("href", "/repos/add");
    first.unmount();
    fakeApi({ "GET /api/me": { body: viewer }, "GET /api/repositories": { body: [repoWidgets] } });
    renderApp("/repos?add=1");
    await screen.findByRole("heading", { name: "Repositories" });
    await screen.findByRole("link", { name: "acme/widgets" });
    // A viewer's old ?add=1 stays on the list.
    expect(screen.getByTestId("location")).toHaveTextContent("/repos?add=1");
    expect(screen.queryByRole("link", { name: "+ Add repository" })).not.toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "Add repository" })).not.toBeInTheDocument();
  });

  it("pauses a repository with the switch, with no confirm, and keeps it in the list", async () => {
    const confirm = vi.fn(() => true);
    vi.stubGlobal("confirm", confirm);
    const fake = fakeApi({
      "GET /api/me": { body: ssoAdmin },
      "GET /api/repositories": { body: [repoPayments, repoWidgets] },
      "GET /api/admin/instances": { body: [instanceGitLab] },
      "PUT /api/admin/repositories/main/acme/payments": {
        body: { ...repoDetail(repoPayments), repo: { ...repoPayments, on: false, paused: true, health: "paused" } },
      },
    });
    renderApp("/repos");
    const widgets = await screen.findByRole("switch", { name: "Review acme/widgets" });
    expect(widgets).toBeDisabled();
    const payments = screen.getByRole("switch", { name: "Review acme/payments" });
    expect(payments).toBeChecked();
    await userEvent.click(payments);
    await vi.waitFor(() => expect(fake.find("PUT", "/api/admin/repositories/main/acme/payments")).toHaveLength(1));
    const [put] = fake.find("PUT", "/api/admin/repositories/main/acme/payments");
    expect(put.body).toEqual({ enabled: false });
    expect(put.headers.get("X-CSRF-Token")).toBe("csrf-123");
    expect(confirm).not.toHaveBeenCalled();
    expect(fake.find("DELETE", "/api/repositories/main/acme/payments")).toHaveLength(0);
    // The list is read again.
    await vi.waitFor(() => expect(fake.find("GET", "/api/repositories").length).toBeGreaterThan(1));
  });

  it("resumes a paused repository with the switch", async () => {
    const fake = fakeApi({
      "GET /api/me": { body: ssoAdmin },
      "GET /api/repositories": { body: [repoToolsPaused] },
      "GET /api/admin/instances": { body: [instanceGitLab] },
      "PUT /api/admin/repositories/main/acme/tools": { body: repoDetail({ ...repoToolsPaused, on: true, paused: false, health: "ok" }) },
    });
    renderApp("/repos");
    const tools = await screen.findByRole("switch", { name: "Review acme/tools" });
    expect(tools).not.toBeChecked();
    expect(tools).toBeEnabled();
    await userEvent.click(tools);
    await vi.waitFor(() => expect(fake.find("PUT", "/api/admin/repositories/main/acme/tools")).toHaveLength(1));
    expect(fake.find("PUT", "/api/admin/repositories/main/acme/tools")[0].body).toEqual({ enabled: true });
  });

  it("shows Paused in the Health column", async () => {
    fakeApi({ "GET /api/me": { body: viewer }, "GET /api/repositories": { body: [repoToolsPaused] } });
    renderApp("/repos");
    const row = (await screen.findByRole("link", { name: "acme/tools" })).closest("tr") as HTMLElement;
    expect(within(row).getByText("Paused")).toHaveClass("pill", "grey");
    expect(within(row).queryByText("OK")).not.toBeInTheDocument();
    expect(within(row).queryByText("Needs attention")).not.toBeInTheDocument();
  });

  it("draws the switch disabled while the instance is being removed", async () => {
    fakeApi({
      "GET /api/me": { body: ssoAdmin },
      "GET /api/repositories": { body: [repoPayments, repoToolsPaused] },
      "GET /api/admin/instances": { body: [{ ...instanceGitLab, removing: true }] },
    });
    renderApp("/repos");
    for (const name of ["Review acme/payments", "Review acme/tools"]) {
      const sw = await screen.findByRole("switch", { name });
      await vi.waitFor(() => expect(sw).toBeDisabled());
    }
  });
});

describe("Repositories: links from the numbers", () => {
  it("links Needs attention to the Setup checks tab, and a failed count to those reviews", async () => {
    fakeApi({ "GET /api/me": { body: viewer }, "GET /api/repositories": { body: [repoPayments, repoWidgets] } });
    renderApp("/repos");
    expect(await screen.findByRole("link", { name: "Setup checks of acme/payments" })).toHaveAttribute("href", "/repos/main/acme/payments?tab=setup");
    expect(screen.getByRole("link", { name: "2 failed reviews of acme/payments" })).toHaveAttribute(
      "href",
      "/reviews?project=acme%2Fpayments&outcome=failed&days=7",
    );
    // No failure, no link.
    expect(screen.queryByRole("link", { name: /failed reviews of acme\/widgets/ })).not.toBeInTheDocument();
  });
});

describe("Repositories: owner, search, filter, sort", () => {
  const three = [repoPayments, repoWidgets, repoToolsPaused];
  const names = () =>
    screen
      .getAllByRole("link", { name: /^acme\// })
      .filter((l) => l.classList.contains("mr"))
      .map((l) => l.textContent);
  const location = () => screen.getByTestId("location");

  it("shows the owner team: a link when open, text when closed, a hint for an instance owner", async () => {
    const closed = { ...repoWidgets, ownerTeam: { id: 2, name: "ops", open: false, viaInstance: true } };
    fakeApi({ "GET /api/me": { body: viewer }, "GET /api/repositories": { body: [repoPayments, closed] } });
    renderApp("/repos");
    const payments = (await screen.findByRole("link", { name: "acme/payments" })).closest("tr") as HTMLElement;
    expect(within(payments).getByRole("link", { name: "payments" })).toHaveAttribute("href", "/teams/1");
    const widgets = screen.getByRole("link", { name: "acme/widgets" }).closest("tr") as HTMLElement;
    expect(within(widgets).queryByRole("link", { name: "ops" })).not.toBeInTheDocument();
    expect(within(widgets).getByText("ops").closest("td")).toHaveAttribute("title", "Owns every repository on main");
  });

  it("marks no owner as a warning link for an admin and as None for others", async () => {
    fakeApi({ "GET /api/me": { body: operator }, "GET /api/repositories": { body: three }, "GET /api/admin/instances": { body: [instanceGitLab] } });
    const first = renderApp("/repos");
    const widgets = (await screen.findByRole("link", { name: "acme/widgets" })).closest("tr") as HTMLElement;
    expect(within(widgets).getByRole("link", { name: "No owner" })).toHaveAttribute("href", "/admin/teams");
    expect(within(widgets).getByRole("link", { name: "No owner" })).toHaveAttribute("title", "Set the owner with the owner tick on a team's Repositories tab");
    first.unmount();
    fakeApi({ "GET /api/me": { body: viewer }, "GET /api/repositories": { body: three } });
    renderApp("/repos");
    const row = (await screen.findByRole("link", { name: "acme/widgets" })).closest("tr") as HTMLElement;
    expect(within(row).getByText("None")).toBeInTheDocument();
    expect(row).not.toHaveTextContent("⚠");
    expect(screen.queryByText(/has no owner|have no owner/)).not.toBeInTheDocument();
  });

  it("tells an admin how many active repositories have no owner and links to the No owner filter", async () => {
    fakeApi({ "GET /api/me": { body: operator }, "GET /api/repositories": { body: three }, "GET /api/admin/instances": { body: [instanceGitLab] } });
    renderApp("/repos");
    expect(await screen.findByText(/1 repository has no owner\./)).toBeInTheDocument();
    await userEvent.click(screen.getByRole("link", { name: "Show it" }));
    expect(location()).toHaveTextContent("team=none");
    expect(names()).toEqual(["acme/tools", "acme/widgets"]);
    expect(screen.queryByText(/has no owner\./)).not.toBeInTheDocument();
  });

  it("shows the No owner filter without the search text", async () => {
    fakeApi({ "GET /api/me": { body: operator }, "GET /api/repositories": { body: three }, "GET /api/admin/instances": { body: [instanceGitLab] } });
    renderApp("/repos?q=zzz");
    await userEvent.click(await screen.findByRole("link", { name: "Show it" }));
    expect(location()).toHaveTextContent("team=none");
    expect(location()).not.toHaveTextContent("q=");
    expect(names()).toEqual(["acme/tools", "acme/widgets"]);
  });

  it("searches the path, ignoring case, and survives odd characters", async () => {
    fakeApi({ "GET /api/me": { body: viewer }, "GET /api/repositories": { body: three } });
    renderApp("/repos");
    await screen.findByRole("link", { name: "acme/payments" });
    expect(screen.queryByText(/shown/)).not.toBeInTheDocument();
    await userEvent.type(screen.getByRole("searchbox", { name: "Search repositories" }), "PAY");
    await vi.waitFor(() => expect(names()).toEqual(["acme/payments"]));
    expect(screen.getByText("1 of 3 shown")).toBeInTheDocument();
    expect(location()).toHaveTextContent("q=PAY");
    await userEvent.clear(screen.getByRole("searchbox", { name: "Search repositories" }));
    await userEvent.type(screen.getByRole("searchbox", { name: "Search repositories" }), "(");
    expect(await screen.findByText("No repository matches.")).toBeInTheDocument();
  });

  it("clears an empty match back to all rows with no q or team", async () => {
    fakeApi({ "GET /api/me": { body: viewer }, "GET /api/repositories": { body: three } });
    renderApp("/repos?q=%25&team=1");
    expect(await screen.findByText("No repository matches.")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Clear" }));
    expect(names()).toHaveLength(3);
    expect(location()).not.toHaveTextContent("q=");
    expect(location()).not.toHaveTextContent("team=");
  });

  it("filters by team from the list itself", async () => {
    fakeApi({ "GET /api/me": { body: viewer }, "GET /api/repositories": { body: three } });
    renderApp("/repos");
    await screen.findByRole("link", { name: "acme/payments" });
    const select = screen.getByRole("combobox", { name: "Team" });
    expect(within(select).getAllByRole("option").map((o) => o.textContent)).toEqual(["All teams", "No owner", "payments"]);
    await userEvent.selectOptions(select, "payments");
    expect(location()).toHaveTextContent("team=1");
    expect(names()).toEqual(["acme/payments"]);
  });

  it("treats an unknown ?team= as All teams", async () => {
    fakeApi({ "GET /api/me": { body: viewer }, "GET /api/repositories": { body: three } });
    renderApp("/repos?team=99");
    await screen.findByRole("link", { name: "acme/payments" });
    expect(screen.getByRole("combobox", { name: "Team" })).toHaveDisplayValue("All teams");
    expect(names()).toHaveLength(3);
  });

  it("sorts by Reviews, biggest first, then reverses", async () => {
    fakeApi({ "GET /api/me": { body: viewer }, "GET /api/repositories": { body: three } });
    renderApp("/repos");
    await screen.findByRole("link", { name: "acme/payments" });
    await userEvent.click(screen.getByRole("button", { name: /^Reviews/ }));
    expect(names()).toEqual(["acme/payments", "acme/widgets", "acme/tools"]);
    await userEvent.click(screen.getByRole("button", { name: /^Reviews/ }));
    expect(names()).toEqual(["acme/tools", "acme/widgets", "acme/payments"]);
  });

  it("+ Add repository is a link to /repos/add", async () => {
    fakeApi({ "GET /api/me": { body: operator }, "GET /api/repositories": { body: three }, "GET /api/admin/instances": { body: [instanceGitLab] } });
    const first = renderApp("/repos?q=pay");
    // The search is the list's: it does not go with the link.
    expect(await screen.findByRole("link", { name: "+ Add repository" })).toHaveAttribute("href", "/repos/add");
    first.unmount();
    // A team filter starts the page's owner team; No owner does not.
    fakeApi({ "GET /api/me": { body: operator }, "GET /api/repositories": { body: three }, "GET /api/admin/instances": { body: [instanceGitLab] } });
    const second = renderApp("/repos?team=1");
    await screen.findByRole("link", { name: "acme/payments" });
    expect(screen.getByRole("link", { name: "+ Add repository" })).toHaveAttribute("href", "/repos/add?team=1");
    second.unmount();
    fakeApi({ "GET /api/me": { body: operator }, "GET /api/repositories": { body: three }, "GET /api/admin/instances": { body: [instanceGitLab] } });
    renderApp("/repos?team=none");
    await screen.findByRole("link", { name: "acme/tools" });
    expect(screen.getByRole("link", { name: "+ Add repository" })).toHaveAttribute("href", "/repos/add");
  });
});
