import { act, fireEvent, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";

import { fakeApi, type Call, type Reply } from "../test/fakeApi";
import {
  instanceDashboardGitLab,
  instanceGitLab,
  librarySkills,
  maintainer,
  myTeams,
  operator,
  ssoAdmin,
  repoDetail,
  repoPayments,
  repoToolsPaused,
  repoWidgets,
  ruleSets,
  skillWritten,
  teamEmpty,
  teamPayments,
  viewer,
} from "../test/fixtures";
import { renderApp } from "../test/render";
import { projectParts, searchWait } from "./AddRepository";
import { noSetup, setupText } from "./ReviewSetup";

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

// settle lets the pending fetches and renders finish under fake timers.
async function settle() {
  for (let i = 0; i < 20; i++) {
    await act(async () => {
      await new Promise<void>((r) => setImmediate(r));
      await vi.advanceTimersByTimeAsync(1);
    });
  }
}

const location = () => screen.getByTestId("location");

// rowSwitchOn names a row's Switch on button: its path has a slash, and the
// bar's Switch on <N> has none.
const rowSwitchOn = /^Switch on .*\//;

// rowOf is the picker's row of a repository: its path and its button or text.
// A path with no group also shows as the name, so take the first match.
const rowOf = (picker: HTMLElement, project: string) => within(picker).getAllByText(project)[0].closest("li") as HTMLElement;

// showAll sets the list's Show filter to All, so rows that are on or paused
// are listed too.
const showAll = async (picker: HTMLElement) => userEvent.selectOptions(await within(picker).findByLabelText("Show"), "all");

describe("Add repository", () => {
  it("has a link back to Repositories and the page title", async () => {
    fakeApi({ "GET /api/me": { body: operator }, "GET /api/admin/instances": { body: [instanceGitLab] } });
    renderApp("/repos/add");
    expect(await screen.findByRole("heading", { name: "Add repository" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "← Repositories" })).toHaveAttribute("href", "/repos");
  });

  it("shows the not-found page to someone who may not add a repository", async () => {
    fakeApi({ "GET /api/me": { body: viewer }, "GET /api/repositories": { body: [repoWidgets] } });
    renderApp("/repos/add");
    expect(await screen.findByRole("heading", { name: "Not found" })).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "Add repository" })).not.toBeInTheDocument();
  });

  it("redirects /repos?add=1 to /repos/add, keeping team", async () => {
    const routes = {
      "GET /api/me": { body: operator },
      "GET /api/repositories": { body: [repoWidgets] },
      "GET /api/admin/instances": { body: [instanceGitLab] },
    };
    fakeApi(routes);
    const first = renderApp("/repos?add=1&team=7");
    await vi.waitFor(() => expect(location()).toHaveTextContent(/^\/repos\/add\?team=7$/));
    expect(await screen.findByRole("region", { name: "Add repository" })).toBeInTheDocument();
    first.unmount();
    // The list's No owner filter and its search are not the page's.
    fakeApi(routes);
    renderApp("/repos?q=pay&team=none&add=1");
    await vi.waitFor(() => expect(location()).toHaveTextContent(/^\/repos\/add$/));
  });

  it("asks an admin for the instance first, then lists that instance's repositories, and switches one on with the CSRF token", async () => {
    const fake = fakeApi({
      "GET /api/me": { body: operator },
      "GET /api/admin/instances": { body: [instanceGitLab, { ...instanceDashboardGitLab, removing: true }] },
      "GET /api/admin/instances/main/repositories?search=": {
        body: { items: [{ instance: "main", project: "acme/payments", platform: "gitlab", state: "off", ownerTeam: "" }], page: 1, hasMore: false, truncated: false, instanceOwner: "" },
      },
      "GET /api/admin/instances/main/repositories?search=pay": {
        body: { items: [{ instance: "main", project: "acme/payments", platform: "gitlab", state: "off", ownerTeam: "" }], page: 1, hasMore: false, truncated: false, instanceOwner: "" },
      },
      "POST /api/repositories": { status: 201, body: repoDetail(repoPayments) },
    });
    renderApp("/repos/add");
    const picker = await screen.findByRole("region", { name: "Add repository" });
    const choose = await within(picker).findByLabelText("Instance");
    // Nothing is listed before one is chosen.
    expect(within(picker).queryByRole("searchbox")).not.toBeInTheDocument();
    expect(fake.calls.filter((c) => c.url.includes("/repositories?search="))).toHaveLength(0);
    // An instance being removed isn't offered.
    expect(within(choose).queryByRole("option", { name: /extra/ })).not.toBeInTheDocument();
    await userEvent.selectOptions(choose, "main");
    expect(await within(picker).findByText("acme/payments")).toBeInTheDocument();
    expect(fake.find("GET", "/api/repositories/available?search=")).toHaveLength(0);

    await userEvent.type(within(picker).getByRole("searchbox", { name: "Search" }), "pay{Enter}");
    await vi.waitFor(() => expect(fake.find("GET", "/api/admin/instances/main/repositories?search=pay")).toHaveLength(1));

    await userEvent.click(within(picker).getByRole("button", { name: "Switch on acme/payments" }));
    const [post] = fake.find("POST", "/api/repositories");
    expect(post.headers.get("X-CSRF-Token")).toBe("csrf-123");
    expect(post.body).toEqual({ project: "acme/payments", instance: "main" });
    expect(await within(picker).findByRole("link", { name: "Open acme/payments" })).toBeInTheDocument();
  });

  it("stays on the page after Switch on and shows the row as switched on", async () => {
    const row = (project: string) => ({ instance: "main", project, platform: "gitlab", state: "off", ownerTeam: "" });
    fakeApi({
      "GET /api/me": { body: operator },
      "GET /api/admin/instances": { body: [instanceGitLab] },
      "GET /api/admin/instances/main/repositories?search=": {
        body: { items: [row("acme/payments"), row("acme/tools")], page: 1, hasMore: false, truncated: false, instanceOwner: "" },
      },
      // The server answers with its own spelling of the path.
      "POST /api/repositories": { status: 201, body: repoDetail({ ...repoPayments, project: "Acme/Payments" }) },
    });
    renderApp("/repos/add");
    const picker = await screen.findByRole("region", { name: "Add repository" });
    await userEvent.selectOptions(await within(picker).findByLabelText("Instance"), "main");
    await userEvent.click(await within(picker).findByRole("button", { name: "Switch on acme/payments" }));
    const open = await within(picker).findByRole("link", { name: "Open acme/payments" });
    expect(open).toHaveAttribute("href", "/repos/main/Acme/Payments");
    expect(rowOf(picker, "acme/payments")).toHaveTextContent("Switched on · defaults · Open");
    expect(within(picker).queryByRole("button", { name: "Switch on acme/payments" })).not.toBeInTheDocument();
    expect(location()).toHaveTextContent(/^\/repos\/add$/);
    // The next one can be switched on too, once the first is settled.
    const next = within(picker).getByRole("button", { name: "Switch on acme/tools" });
    await vi.waitFor(() => expect(next).toBeEnabled());
  });

  describe("the owner team select", () => {
    const routes = (teams = [teamPayments, teamEmpty]) => ({
      "GET /api/me": { body: operator },
      "GET /api/repositories": { body: [repoWidgets] },
      "GET /api/admin/instances": { body: [instanceGitLab] },
      "GET /api/teams": { body: teams },
      "GET /api/admin/instances/main/repositories?search=": {
        body: { items: [{ instance: "main", project: "acme/payments", platform: "gitlab", state: "off", ownerTeam: "" }], page: 1, hasMore: false, truncated: false, instanceOwner: "" },
      },
      "POST /api/repositories": { status: 201, body: repoDetail(repoPayments) },
    });

    it("lists None first, then every team, and sends the chosen team with the switch-on", async () => {
      const fake = fakeApi(routes());
      renderApp("/repos/add");
      const picker = await screen.findByRole("region", { name: "Add repository" });
      await userEvent.selectOptions(await within(picker).findByLabelText("Instance"), "main");
      const select = await within(picker).findByLabelText("Owner team");
      expect(within(select).getAllByRole("option").map((o) => o.textContent)).toEqual(["None", "Payments", "Platform"]);
      await userEvent.selectOptions(select, "Payments");
      await userEvent.click(await within(picker).findByRole("button", { name: "Switch on acme/payments" }));
      const [post] = fake.find("POST", "/api/repositories");
      expect(post.body).toEqual({ project: "acme/payments", instance: "main", ownerTeam: teamPayments.id });
    });

    it("reads the team lists and the owner team again after a switch-on with an owner team", async () => {
      fakeApi(routes());
      const { client } = renderApp("/repos/add");
      const spy = vi.spyOn(client, "invalidateQueries");
      const picker = await screen.findByRole("region", { name: "Add repository" });
      await userEvent.selectOptions(await within(picker).findByLabelText("Instance"), "main");
      await userEvent.selectOptions(await within(picker).findByLabelText("Owner team"), "Payments");
      await userEvent.click(await within(picker).findByRole("button", { name: "Switch on acme/payments" }));
      const keys = () => spy.mock.calls.map((c) => JSON.stringify((c[0] as { queryKey: unknown[] }).queryKey));
      await vi.waitFor(() => expect(keys()).toContain('["repositories"]'));
      for (const k of ["[\"teams\"]", "[\"my-teams\"]", `["team",${teamPayments.id}]`]) {
        expect(keys()).toContain(k);
      }
    });

    it("sends no ownerTeam with None", async () => {
      const fake = fakeApi(routes());
      renderApp("/repos/add");
      const picker = await screen.findByRole("region", { name: "Add repository" });
      await userEvent.selectOptions(await within(picker).findByLabelText("Instance"), "main");
      await within(picker).findByLabelText("Owner team");
      await userEvent.click(await within(picker).findByRole("button", { name: "Switch on acme/payments" }));
      const [post] = fake.find("POST", "/api/repositories");
      expect(post.body).toEqual({ project: "acme/payments", instance: "main" });
    });

    it("does not take the No owner filter as the owner team", async () => {
      const fake = fakeApi(routes());
      renderApp("/repos/add?team=none");
      const picker = await screen.findByRole("region", { name: "Add repository" });
      await userEvent.selectOptions(await within(picker).findByLabelText("Instance"), "main");
      expect(await within(picker).findByLabelText("Owner team")).toHaveDisplayValue("None");
      await userEvent.click(await within(picker).findByRole("button", { name: "Switch on acme/payments" }));
      const [post] = fake.find("POST", "/api/repositories");
      expect(post.body).toEqual({ project: "acme/payments", instance: "main" });
    });

    it("starts the owner team from a numeric ?team=", async () => {
      fakeApi(routes());
      renderApp(`/repos/add?team=${teamPayments.id}`);
      const picker = await screen.findByRole("region", { name: "Add repository" });
      await userEvent.selectOptions(await within(picker).findByLabelText("Instance"), "main");
      expect(await within(picker).findByLabelText("Owner team")).toHaveValue(String(teamPayments.id));
    });

    it("says which team owns the whole instance today", async () => {
      const widgets = { ...teamEmpty, id: 4, name: "Widgets", repos: [{ instance: "main", project: "", owner: true }] };
      fakeApi(routes([teamPayments, widgets]));
      renderApp("/repos/add");
      const picker = await screen.findByRole("region", { name: "Add repository" });
      await userEvent.selectOptions(await within(picker).findByLabelText("Instance"), "main");
      expect(await within(picker).findByText("Owner today: Widgets (all repositories of main)")).toBeInTheDocument();
    });
  });

  it("says what to do when the repository can't be reached any more", async () => {
    fakeApi({
      "GET /api/me": { body: operator },
      "GET /api/admin/instances": { body: [instanceGitLab] },
      "GET /api/admin/instances/main/repositories?search=": {
        body: { items: [{ instance: "main", project: "acme/payments", platform: "gitlab", state: "off", ownerTeam: "" }], page: 1, hasMore: false, truncated: false, instanceOwner: "" },
      },
      "POST /api/repositories": { status: 404, body: { error: "not found" } },
    });
    renderApp("/repos/add");
    const picker = await screen.findByRole("region", { name: "Add repository" });
    await userEvent.selectOptions(await within(picker).findByLabelText("Instance"), "main");
    await userEvent.click(await within(picker).findByRole("button", { name: "Switch on acme/payments" }));
    expect(await screen.findByText(/can't reach this repository now/)).toBeInTheDocument();
    expect(screen.queryByText("not found")).not.toBeInTheDocument();
    // The row keeps its button.
    expect(within(picker).getByRole("button", { name: "Switch on acme/payments" })).toBeInTheDocument();
  });

  const gitlabPage = (from: number, count: number, page: number, hasMore: boolean, truncated = false) => ({
    items: Array.from({ length: count }, (_, i) => ({
      instance: "main",
      project: `acme/repo-${String(from + i).padStart(3, "0")}`,
      platform: "gitlab",
      state: "off",
      ownerTeam: "",
    })),
    page,
    hasMore,
    truncated,
    instanceOwner: "",
  });

  const openPicker = async () => {
    renderApp("/repos/add");
    const picker = await screen.findByRole("region", { name: "Add repository" });
    await userEvent.selectOptions(await within(picker).findByLabelText("Instance"), "main");
    return picker;
  };

  it("lists 50 at a time: Load more appends the next page and goes away on the last", async () => {
    const fake = fakeApi({
      "GET /api/me": { body: operator },
      "GET /api/admin/instances": { body: [instanceGitLab] },
      "GET /api/admin/instances/main/repositories?search=": { body: gitlabPage(0, 50, 1, true) },
      "GET /api/admin/instances/main/repositories?search=&page=2": { body: gitlabPage(50, 49, 2, true) },
      "GET /api/admin/instances/main/repositories?search=&page=3": { body: gitlabPage(99, 5, 3, false) },
    });
    const picker = await openPicker();
    expect(await within(picker).findByText("acme/repo-000")).toBeInTheDocument();
    expect(within(picker).getAllByRole("button", { name: rowSwitchOn })).toHaveLength(50);

    await userEvent.click(within(picker).getByRole("button", { name: "Load more" }));
    expect(await within(picker).findByText("acme/repo-050")).toBeInTheDocument();
    // The first page stays, and the next is under it.
    expect(within(picker).getByText("acme/repo-000")).toBeInTheDocument();
    expect(within(picker).getAllByRole("button", { name: rowSwitchOn })).toHaveLength(99);
    expect(fake.find("GET", "/api/admin/instances/main/repositories?search=&page=2")).toHaveLength(1);

    await userEvent.click(within(picker).getByRole("button", { name: "Load more" }));
    expect(await within(picker).findByText("acme/repo-103")).toBeInTheDocument();
    expect(within(picker).getAllByRole("button", { name: rowSwitchOn })).toHaveLength(104);
    expect(within(picker).queryByRole("button", { name: "Load more" })).not.toBeInTheDocument();
    expect(within(picker).queryByText("No repository to switch on.")).not.toBeInTheDocument();
    // Nothing was read ahead.
    expect(fake.calls.filter((c) => c.url.includes("/repositories?"))).toHaveLength(3);
  });

  it("starts again at page 1 for a new search", async () => {
    const fake = fakeApi({
      "GET /api/me": { body: operator },
      "GET /api/admin/instances": { body: [instanceGitLab] },
      "GET /api/admin/instances/main/repositories?search=": { body: gitlabPage(0, 50, 1, true) },
      "GET /api/admin/instances/main/repositories?search=&page=2": { body: gitlabPage(50, 10, 2, false) },
      "GET /api/admin/instances/main/repositories?search=pay": {
        body: { items: [{ instance: "main", project: "acme/payments", platform: "gitlab", state: "off", ownerTeam: "" }], page: 1, hasMore: true, truncated: false, instanceOwner: "" },
      },
    });
    const picker = await openPicker();
    await within(picker).findByText("acme/repo-000");
    await userEvent.click(within(picker).getByRole("button", { name: "Load more" }));
    await within(picker).findByText("acme/repo-050");

    await userEvent.type(within(picker).getByRole("searchbox", { name: "Search" }), "pay{Enter}");
    expect(await within(picker).findByText("acme/payments")).toBeInTheDocument();
    // Only the search's first page: the old list is gone, and Load more is the search's.
    expect(within(picker).getAllByRole("button", { name: rowSwitchOn })).toHaveLength(1);
    expect(within(picker).queryByText("acme/repo-000")).not.toBeInTheDocument();
    expect(within(picker).getByRole("button", { name: "Load more" })).toBeEnabled();
    expect(fake.find("GET", "/api/admin/instances/main/repositories?search=pay")).toHaveLength(1);
    expect(fake.calls.some((c) => c.url.includes("search=pay&page="))).toBe(false);
  });

  it("keeps the list and offers Load more again when the next page fails", async () => {
    let fail = true;
    fakeApi({
      "GET /api/me": { body: operator },
      "GET /api/admin/instances": { body: [instanceGitLab] },
      "GET /api/admin/instances/main/repositories?search=": { body: gitlabPage(0, 50, 1, true) },
      "GET /api/admin/instances/main/repositories?search=&page=2": () =>
        fail ? { status: 502, body: { error: "could not ask GitLab" } } : { body: gitlabPage(50, 1, 2, false) },
    });
    const picker = await openPicker();
    await within(picker).findByText("acme/repo-000");
    await userEvent.click(within(picker).getByRole("button", { name: "Load more" }));
    expect(await within(picker).findByText("could not ask GitLab")).toBeInTheDocument();
    expect(within(picker).getAllByRole("button", { name: rowSwitchOn })).toHaveLength(50);

    fail = false;
    await userEvent.click(within(picker).getByRole("button", { name: "Load more" }));
    expect(await within(picker).findByText("acme/repo-050")).toBeInTheDocument();
    expect(within(picker).queryByText("could not ask GitLab")).not.toBeInTheDocument();
  });

  it("says when the list is cut short, and offers Load more after an empty page", async () => {
    fakeApi({
      "GET /api/me": { body: operator },
      "GET /api/admin/instances": { body: [instanceGitLab] },
      "GET /api/admin/instances/main/repositories?search=": { body: { items: [], page: 1, hasMore: true, truncated: true, instanceOwner: "" } },
    });
    const picker = await openPicker();
    expect(await within(picker).findByText(/too long to read whole/)).toBeInTheDocument();
    // A page can be empty and not the last: no "nothing" yet, but Load more.
    expect(within(picker).queryByText("No repository to switch on.")).not.toBeInTheDocument();
    expect(within(picker).getByText("Everything on this page is already switched on.")).toBeInTheDocument();
    expect(within(picker).getByRole("button", { name: "Load more" })).toBeInTheDocument();
  });

  it("says so when a later page is empty because everything on it is switched on", async () => {
    fakeApi({
      "GET /api/me": { body: operator },
      "GET /api/admin/instances": { body: [instanceGitLab] },
      "GET /api/admin/instances/main/repositories?search=": { body: gitlabPage(0, 3, 1, true) },
      "GET /api/admin/instances/main/repositories?search=&page=2": { body: gitlabPage(3, 0, 2, true) },
    });
    const picker = await openPicker();
    await within(picker).findByText("acme/repo-000");
    expect(within(picker).queryByText("Everything on this page is already switched on.")).not.toBeInTheDocument();
    await userEvent.click(within(picker).getByRole("button", { name: "Load more" }));
    expect(await within(picker).findByText("Everything on this page is already switched on.")).toBeInTheDocument();
    expect(within(picker).getAllByRole("button", { name: rowSwitchOn })).toHaveLength(3);
  });

  it("never shows the no-default-skills warning", async () => {
    fakeApi({
      "GET /api/me": { body: ssoAdmin },
      "GET /api/admin/instances": { body: [instanceGitLab] },
      "GET /api/admin/instances/main/repositories?search=": { body: { items: [], page: 1, hasMore: false, truncated: false, instanceOwner: "" } },
      "GET /api/skills": { body: librarySkills.map((s) => ({ ...s, inDefaults: false })) },
    });
    renderApp("/repos/add");
    const picker = await screen.findByRole("region", { name: "Add repository" });
    await userEvent.selectOptions(await within(picker).findByLabelText("Instance"), "main");
    await within(picker).findByText("No repository to switch on.");
    expect(within(picker).queryByText(/No default skills are set/)).not.toBeInTheDocument();
    expect(within(picker).queryByRole("link", { name: "Set default skills" })).not.toBeInTheDocument();
    expect(within(picker).queryByRole("note")).not.toBeInTheDocument();
  });

  it("shows the error when the instance's list can't be read", async () => {
    fakeApi({
      "GET /api/me": { body: ssoAdmin },
      "GET /api/admin/instances": { body: [instanceGitLab] },
      "GET /api/admin/instances/main/repositories?search=": { status: 502, body: { error: "could not ask GitLab" } },
    });
    renderApp("/repos/add");
    const picker = await screen.findByRole("region", { name: "Add repository" });
    await userEvent.selectOptions(await within(picker).findByLabelText("Instance"), "main");
    expect(await within(picker).findByText("could not ask GitLab")).toBeInTheDocument();
  });

  describe("the picker for maintainers", () => {
    const row = (project: string, state: "off" | "paused" | "on", ownerTeam = "", config = false) => ({
      instance: "main",
      project,
      platform: "gitlab",
      state,
      ownerTeam,
      config,
    });
    const page = (items: unknown[], instanceOwner = "") => ({ items, page: 1, hasMore: false, truncated: false, instanceOwner });
    const payments = { ...myTeams[0] };
    const routes = (items: unknown[], instanceOwner = "", teams = myTeams) => ({
      "GET /api/me": { body: maintainer },
      "GET /api/repositories": { body: [repoWidgets] },
      "GET /api/me/teams": { body: teams },
      "GET /api/repositories/available?instance=main&search=": { body: page(items, instanceOwner) },
      "POST /api/repositories": { status: 201, body: repoDetail(repoPayments, "maintainer") },
      "POST /api/repositories/main/acme/payments/claim": { body: repoDetail(repoPayments, "maintainer") },
      "PUT /api/admin/repositories/main/acme/payments": { body: repoDetail(repoPayments, "maintainer") },
      "PUT /api/admin/repositories/main/acme/tools": { body: repoDetail({ ...repoToolsPaused, on: true, paused: false, health: "ok" }, "maintainer") },
    });
    const open = async (path = "/repos/add") => {
      renderApp(path);
      const picker = await screen.findByRole("region", { name: "Add repository" });
      const choose = await within(picker).findByLabelText("Instance");
      // Only the instances the session may onboard on, with no admin read.
      expect(within(choose).getAllByRole("option").map((o) => o.textContent)).toEqual(["Choose an instance", "main"]);
      await userEvent.selectOptions(choose, "main");
      await showAll(picker);
      return picker;
    };

    it("Onboard: an off row sends the maintainer's only team, and the team select is hidden", async () => {
      const fake = fakeApi(routes([row("acme/payments", "off")]));
      const picker = await open();
      await userEvent.click(await within(picker).findByRole("button", { name: "Onboard acme/payments" }));
      expect(within(picker).queryByLabelText("Owner team")).not.toBeInTheDocument();
      const [post] = fake.find("POST", "/api/repositories");
      expect(post.headers.get("X-CSRF-Token")).toBe("csrf-maint");
      expect(post.body).toEqual({ project: "acme/payments", instance: "main", ownerTeam: payments.id });
      expect(fake.find("GET", "/api/admin/instances")).toHaveLength(0);
      await within(picker).findByRole("link", { name: "Open acme/payments" });
      expect(rowOf(picker, "acme/payments")).toHaveTextContent("Switched on · defaults · Open");
      expect(location()).toHaveTextContent(/^\/repos\/add$/);
    });

    it("Claim: an on row with no owner posts the chosen team and reads the lists again", async () => {
      const fake = fakeApi(routes([row("acme/payments", "on")]));
      const { client } = renderApp("/repos/add");
      const spy = vi.spyOn(client, "invalidateQueries");
      const picker = await screen.findByRole("region", { name: "Add repository" });
      await userEvent.selectOptions(await within(picker).findByLabelText("Instance"), "main");
      await showAll(picker);
      await userEvent.click(await within(picker).findByRole("button", { name: "Claim acme/payments" }));
      const [post] = fake.find("POST", "/api/repositories/main/acme/payments/claim");
      expect(post.body).toEqual({ team: payments.id });
      const keys = () => spy.mock.calls.map((c) => JSON.stringify((c[0] as { queryKey: unknown[] }).queryKey));
      await vi.waitFor(() => expect(keys()).toContain('["repositories"]'));
      for (const k of ['["available"]', '["my-teams"]', '["teams"]', '["repo-knowledge"]']) expect(keys()).toContain(k);
    });

    it("Claim and Resume stay on the page", async () => {
      fakeApi(routes([row("acme/payments", "on"), row("acme/tools", "paused", "Payments")]));
      const picker = await open();
      await userEvent.click(await within(picker).findByRole("button", { name: "Claim acme/payments" }));
      expect(await within(picker).findByRole("link", { name: "Open acme/payments" })).toHaveAttribute("href", "/repos/main/acme/payments");
      expect(rowOf(picker, "acme/payments")).toHaveTextContent("Claimed · Open");
      const resume = within(picker).getByRole("button", { name: "Resume acme/tools" });
      await vi.waitFor(() => expect(resume).toBeEnabled());
      await userEvent.click(resume);
      expect(await within(picker).findByRole("link", { name: "Open acme/tools" })).toHaveAttribute("href", "/repos/main/acme/tools");
      expect(rowOf(picker, "acme/tools")).toHaveTextContent("Resumed · Open");
      expect(location()).toHaveTextContent(/^\/repos\/add$/);
    });

    it("Claim: a paused row with no owner is also Claim", async () => {
      fakeApi(routes([row("acme/payments", "paused")]));
      const picker = await open();
      expect(await within(picker).findByRole("button", { name: "Claim acme/payments" })).toBeInTheDocument();
    });

    it("says managed by the config file, with no Claim, for a config row without an owner", async () => {
      fakeApi(routes([row("acme/payments", "on", "", true)]));
      const picker = await open();
      expect(await within(picker).findByText("managed by the config file")).toBeInTheDocument();
      expect(within(picker).queryByRole("button", { name: "Claim acme/payments" })).not.toBeInTheDocument();
    });

    it("Resume: a paused row owned by the maintainer's team puts it back with PUT enabled", async () => {
      const fake = fakeApi(routes([row("acme/payments", "paused", "Payments")]));
      const picker = await open();
      await userEvent.click(await within(picker).findByRole("button", { name: "Resume acme/payments" }));
      const [put] = fake.find("PUT", "/api/admin/repositories/main/acme/payments");
      expect(put.body).toEqual({ enabled: true });
      expect(within(picker).queryByRole("button", { name: "Claim acme/payments" })).not.toBeInTheDocument();
    });

    it("shows the state and owner badge, with no button, for a row another team owns", async () => {
      fakeApi(routes([row("acme/payments", "on", "Platform"), row("acme/tools", "paused", "Platform")]));
      const picker = await open();
      expect(await within(picker).findByText("On · Platform")).toBeInTheDocument();
      expect(within(picker).getByText("Paused · Platform")).toBeInTheDocument();
      expect(within(picker).queryByRole("button", { name: /payments|tools/ })).not.toBeInTheDocument();
    });

    it("shows On · <team> (your team) for an on row the maintainer's own team owns", async () => {
      fakeApi(routes([row("acme/payments", "on", "Payments")]));
      const picker = await open();
      expect(await within(picker).findByText("On · Payments (your team)")).toBeInTheDocument();
      expect(within(picker).queryByRole("button", { name: /payments/ })).not.toBeInTheDocument();
    });

    it("pre-selects the team named in ?team= for a maintainer of several teams", async () => {
      const second = { ...myTeams[1], id: 9, name: "Core", role: "maintainer" as const };
      fakeApi(routes([row("acme/payments", "off")], "", [myTeams[0], second, myTeams[1]]));
      const picker = await open("/repos/add?team=9");
      expect(await within(picker).findByLabelText("Owner team")).toHaveValue("9");
      expect(within(picker).getByRole("button", { name: "Onboard acme/payments" })).toBeEnabled();
    });

    it("asks for the team when the maintainer has more than one, with no None", async () => {
      const second = { ...myTeams[1], id: 9, name: "Core", role: "maintainer" as const };
      const fake = fakeApi(routes([row("acme/payments", "off")], "", [myTeams[0], second, myTeams[1]]));
      const picker = await open();
      const select = await within(picker).findByLabelText("Owner team");
      expect(within(select).getAllByRole("option").map((o) => o.textContent)).toEqual(["Choose a team", "Payments", "Core"]);
      expect(within(picker).getByRole("button", { name: "Onboard acme/payments" })).toBeDisabled();
      await userEvent.selectOptions(select, "Core");
      await userEvent.click(within(picker).getByRole("button", { name: "Onboard acme/payments" }));
      expect(fake.find("POST", "/api/repositories")[0].body).toEqual({ project: "acme/payments", instance: "main", ownerTeam: 9 });
    });

    it("replaces the select with the instance owner's line when the whole instance has an owner", async () => {
      const fake = fakeApi(routes([row("acme/payments", "off", "Payments")], "Payments"));
      const picker = await open();
      expect(await within(picker).findByText("Payments (all repositories of main)")).toBeInTheDocument();
      expect(within(picker).queryByLabelText("Owner team")).not.toBeInTheDocument();
      await userEvent.click(within(picker).getByRole("button", { name: "Onboard acme/payments" }));
      expect(fake.find("POST", "/api/repositories")[0].body).toEqual({ project: "acme/payments", instance: "main", ownerTeam: payments.id });
    });

    it("gives an admin Resume on a paused row, and no button on an on row", async () => {
      const fake = fakeApi({
        "GET /api/me": { body: ssoAdmin },
        "GET /api/admin/instances": { body: [instanceGitLab] },
        "GET /api/admin/instances/main/repositories?search=": {
          body: page([row("acme/payments", "paused"), row("acme/tools", "on"), row("acme/new", "off")]),
        },
        "PUT /api/admin/repositories/main/acme/payments": { body: repoDetail(repoPayments) },
      });
      renderApp("/repos/add");
      const picker = await screen.findByRole("region", { name: "Add repository" });
      await userEvent.selectOptions(await within(picker).findByLabelText("Instance"), "main");
      await showAll(picker);
      expect(await within(picker).findByRole("button", { name: "Switch on acme/new" })).toBeInTheDocument();
      expect(within(rowOf(picker, "acme/payments")).getByText("Paused · no owner")).toBeInTheDocument();
      expect(within(picker).queryByRole("button", { name: /acme\/tools/ })).not.toBeInTheDocument();
      await userEvent.click(within(picker).getByRole("button", { name: "Resume acme/payments" }));
      expect(fake.find("PUT", "/api/admin/repositories/main/acme/payments")[0].body).toEqual({ enabled: true });
      expect(await within(picker).findByText(/Resumed ·/)).toBeInTheDocument();
    });
  });

  it("shows an admin On · <team> on an on row that has an owner, and pre-selects ?team=", async () => {
    fakeApi({
      "GET /api/me": { body: ssoAdmin },
      "GET /api/admin/instances": { body: [instanceGitLab] },
      "GET /api/teams": { body: [teamPayments, teamEmpty] },
      "GET /api/admin/instances/main/repositories?search=": {
        body: {
          items: [{ instance: "main", project: "acme/tools", platform: "gitlab", state: "on", ownerTeam: "Payments" }],
          page: 1,
          hasMore: false,
          truncated: false,
          instanceOwner: "",
        },
      },
    });
    renderApp(`/repos/add?team=${teamEmpty.id}`);
    const picker = await screen.findByRole("region", { name: "Add repository" });
    await userEvent.selectOptions(await within(picker).findByLabelText("Instance"), "main");
    await showAll(picker);
    expect(await within(picker).findByText("On · Payments")).toBeInTheDocument();
    expect(await within(picker).findByLabelText("Owner team")).toHaveValue(String(teamEmpty.id));
  });
});

describe("Add repository: the layout", () => {
  const item = (project: string, state: "off" | "paused" | "on" = "off", ownerTeam = "") => ({
    instance: "main",
    project,
    platform: "gitlab",
    state,
    ownerTeam,
    config: false,
  });
  const listPage = (items: unknown[], hasMore = false) => ({ items, page: 1, hasMore, truncated: false, instanceOwner: "", builtInRulesOff: "" });
  const routes = (items: unknown[], extra: Record<string, unknown> = {}) => ({
    "GET /api/me": { body: operator },
    "GET /api/admin/instances": { body: [instanceGitLab] },
    "GET /api/teams": { body: [teamPayments, teamEmpty] },
    "GET /api/admin/instances/main/repositories?search=": { body: listPage(items) },
    ...extra,
  });
  const open = async () => {
    renderApp("/repos/add");
    const picker = await screen.findByRole("region", { name: "Add repository" });
    await userEvent.selectOptions(await within(picker).findByLabelText("Instance"), "main");
    return picker;
  };

  it("has the description and one numbered card per step, the later ones after an instance is chosen", async () => {
    fakeApi(routes([item("acme/payments")]));
    renderApp("/repos/add");
    const picker = await screen.findByRole("region", { name: "Add repository" });
    expect(screen.getByText("Choose where it lives, who owns it and what the review checks, then switch it on.")).toBeInTheDocument();
    const where = within(picker).getByRole("region", { name: "Where and who" });
    expect(within(picker).queryByRole("region", { name: "Pick repositories" })).not.toBeInTheDocument();
    // Instance and Owner team sit side by side in step 1, the owner team with its hint.
    await userEvent.selectOptions(await within(where).findByLabelText("Instance"), "main");
    expect(within(where).getByLabelText("Owner team")).toHaveAccessibleDescription("Its maintainers can tune and pause it.");
    expect(within(picker).getByRole("region", { name: "Review setup" })).toBeInTheDocument();
    const list = within(picker).getByRole("region", { name: "Pick repositories" });
    expect(within(list).getByRole("searchbox", { name: "Search" })).toBeInTheDocument();
    expect(within(list).queryByRole("button", { name: "Search" })).not.toBeInTheDocument();
  });

  it("shows the group path small and the name on its own line", async () => {
    fakeApi(routes([item("acme/platform/widgets"), item("tools")]));
    const picker = await open();
    const row = rowOf(picker, "acme/platform/widgets");
    expect(within(row).getByText("acme / platform")).toHaveClass("text-xs");
    expect(within(row).getByText("widgets")).toHaveClass("font-medium");
    // A path with no group is the name alone.
    expect(rowOf(picker, "tools")).toHaveTextContent(/^toolstoolsSwitch on$/);
    expect(projectParts("acme/platform/widgets")).toEqual({ group: "acme / platform", name: "widgets" });
    expect(projectParts("tools")).toEqual({ group: "", name: "tools" });
  });

  it("lists the off repositories by default, counts them, and All shows the rest with their state badges", async () => {
    fakeApi(routes([item("acme/new"), item("acme/payments", "on", "Payments"), item("acme/tools", "paused")]));
    const picker = await open();
    const list = within(picker).getByRole("region", { name: "Pick repositories" });
    expect(await within(list).findByRole("button", { name: "Switch on acme/new" })).toBeInTheDocument();
    expect(within(list).getByLabelText("Show")).toHaveDisplayValue("Off only");
    expect(list).toHaveTextContent("3 repositories the review bot can reach · 1 off");
    expect(within(list).queryByText("acme/payments")).not.toBeInTheDocument();
    await showAll(picker);
    expect(within(rowOf(picker, "acme/payments")).getByText("On · Payments")).toBeInTheDocument();
    expect(within(rowOf(picker, "acme/tools")).getByText("Paused · no owner")).toBeInTheDocument();
    expect(within(rowOf(picker, "acme/tools")).getByRole("button", { name: "Resume acme/tools" })).toBeInTheDocument();
  });

  it("says when Off only hides every row read", async () => {
    fakeApi(routes([item("acme/payments", "on")]));
    const picker = await open();
    expect(await within(picker).findByText("Every repository here is on or paused. Show all to see them.")).toBeInTheDocument();
    expect(within(picker).queryByText("No repository to switch on.")).not.toBeInTheDocument();
  });

  it("counts only the pages read while there are more, and says when it counts a search", async () => {
    const page = (items: unknown[], hasMore: boolean) => ({ body: listPage(items, hasMore) });
    fakeApi({
      ...routes([]),
      "GET /api/admin/instances/main/repositories?search=": page([item("acme/a"), item("acme/b", "on")], true),
      "GET /api/admin/instances/main/repositories?search=pay": page([item("acme/payments")], false),
    });
    const picker = await open();
    const list = within(picker).getByRole("region", { name: "Pick repositories" });
    expect(await within(list).findByText("2 repositories loaded so far · 1 off")).toBeInTheDocument();
    await userEvent.type(within(list).getByRole("searchbox", { name: "Search" }), "pay{Enter}");
    expect(await within(list).findByText("1 repository match the search · 1 off")).toBeInTheDocument();
  });

  it("keeps a row switched on here under Off only after the list is read again", async () => {
    let on = false;
    fakeApi(
      routes([], {
        "GET /api/admin/instances/main/repositories?search=": () => ({ body: listPage([item("acme/payments", on ? "on" : "off")]) }),
        "POST /api/repositories": () => {
          on = true;
          return { status: 201, body: repoDetail(repoPayments) };
        },
      }),
    );
    const picker = await open();
    await userEvent.click(await within(picker).findByRole("button", { name: "Switch on acme/payments" }));
    await within(picker).findByRole("link", { name: "Open acme/payments" });
    await within(picker).findByText(/0 off$/);
    expect(rowOf(picker, "acme/payments")).toHaveTextContent("Switched on · defaults · Open");
  });

  it("folded, shows the chosen setup as chips", async () => {
    const skill = (name: string) => ({ ...skillWritten, name, inDefaults: true });
    fakeApi(
      routes([item("acme/payments")], {
        "GET /api/skills": { body: [skill("a"), skill("b")] },
        "GET /api/built-in-rules": { body: [{ name: "r1", paths: ["r1/**"], rule: "Check r1." }] },
      }),
    );
    const picker = await open();
    const setup = within(picker).getByRole("region", { name: "Review setup" });
    const chips = () => within(within(setup).getByRole("list", { name: "Chosen setup" })).getAllByRole("listitem").map((c) => c.textContent);
    await vi.waitFor(() => expect(chips()).toEqual(["Skill: a", "Skill: b"]));
    await userEvent.click(within(setup).getByRole("button", { name: "Edit" }));
    await userEvent.click(within(setup).getByRole("checkbox", { name: "Skill b" }));
    await userEvent.click(within(setup).getByRole("checkbox", { name: "Built-in rule r1" }));
    await userEvent.click(within(setup).getByRole("button", { name: "Done" }));
    expect(chips()).toEqual(["Skill: a", "Built-in rule: r1"]);
    expect(within(setup).getByText("It applies to every repository you switch on below.")).toBeInTheDocument();
    expect(setup).not.toHaveTextContent("The default setup.");
  });

  it("shows a maintainer's only team as text beside the instance", async () => {
    fakeApi({
      "GET /api/me": { body: maintainer },
      "GET /api/me/teams": { body: myTeams },
      "GET /api/repositories/available?instance=main&search=": { body: listPage([item("acme/payments")]) },
    });
    renderApp("/repos/add");
    const where = await screen.findByRole("region", { name: "Where and who" });
    expect(within(where).getByText("Choose an instance first.")).toBeInTheDocument();
    await userEvent.selectOptions(within(where).getByLabelText("Instance"), "main");
    expect(await within(where).findByText(myTeams[0].name)).toBeInTheDocument();
    expect(within(where).queryByLabelText("Owner team")).not.toBeInTheDocument();
  });

  it("searches a moment after typing stops, with no Search button", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "Date"] });
    const fake = fakeApi(
      routes([item("acme/payments")], { "GET /api/admin/instances/main/repositories?search=pay": { body: listPage([item("acme/payments")]) } }),
    );
    renderApp("/repos/add");
    await settle();
    fireEvent.change(screen.getByLabelText("Instance"), { target: { value: "main" } });
    await settle();
    fireEvent.change(screen.getByRole("searchbox", { name: "Search" }), { target: { value: " pay " } });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(searchWait - 50);
    });
    // Nothing is sent while the typing may go on.
    expect(fake.find("GET", "/api/admin/instances/main/repositories?search=pay")).toHaveLength(0);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(50);
    });
    await settle();
    expect(fake.find("GET", "/api/admin/instances/main/repositories?search=pay")).toHaveLength(1);
  });
});

describe("setupText", () => {
  it("says defaults when nothing differs, and counts the parts sent", () => {
    expect(setupText(noSetup)).toBe("defaults");
    expect(setupText({ skills: ["a", "b"], builtInRules: ["go"] })).toBe("2 skills, 1 built-in rule");
    expect(setupText({ skills: null, builtInRules: ["r1", "r2", "r3"] })).toBe("3 built-in rules");
  });
});

describe("Add repository: the review setup", () => {
  const skill = (name: string, inDefaults = false) => ({ ...skillWritten, name, inDefaults });
  const ruleSet = (name: string, inDefaults = false) => ({ ...ruleSets[0], name, inDefaults });
  const builtIn = (name: string) => ({ name, paths: [`${name}/**`], rule: `Check ${name}.` });
  const offRow = (project: string) => ({ instance: "main", project, platform: "gitlab", state: "off", ownerTeam: "" });
  // routes are an admin's, with skills a (the default), b and c, rule sets x
  // and y and built-in rules r1 and r2.
  const routes = ({
    skills = [skill("a", true), skill("b"), skill("c")],
    sets = [ruleSet("x"), ruleSet("y")],
    items = [offRow("acme/payments")],
    off = "",
  } = {}) => ({
    "GET /api/me": { body: operator },
    "GET /api/admin/instances": { body: [instanceGitLab] },
    "GET /api/teams": { body: [teamPayments, teamEmpty] },
    "GET /api/skills": { body: skills },
    "GET /api/rule-sets": { body: sets },
    "GET /api/built-in-rules": { body: [builtIn("r1"), builtIn("r2")] },
    "GET /api/admin/instances/main/repositories?search=": {
      body: { items, page: 1, hasMore: false, truncated: false, instanceOwner: "", builtInRulesOff: off },
    },
    // The answer names the repository the request named.
    "POST /api/repositories": (call: { body: unknown }) => ({
      status: 201,
      body: repoDetail({ ...repoPayments, project: (call.body as { project: string }).project }),
    }),
  });
  // open shows the page with instance main chosen and its list read.
  const open = async () => {
    renderApp("/repos/add");
    const picker = await screen.findByRole("region", { name: "Add repository" });
    await userEvent.selectOptions(await within(picker).findByLabelText("Instance"), "main");
    await within(picker).findAllByRole("button", { name: /^Switch on / });
    return picker;
  };
  // setupOf is the Review setup card, once its lists are read. It may be
  // folded: what is inside is in the page, only hidden.
  const setupOf = async (picker: HTMLElement) => {
    const setup = within(picker).getByRole("region", { name: "Review setup" });
    await within(setup).findByRole("group", { name: "Enable skills", hidden: true });
    await within(setup).findByRole("checkbox", { name: "Built-in rule r1", hidden: true });
    return setup;
  };
  // expand opens the card when it is folded.
  const expand = async (setup: HTMLElement) => {
    const edit = within(setup).queryByRole("button", { name: "Edit" });
    if (edit) await userEvent.click(edit);
  };
  const tick = (setup: HTMLElement, name: string) => userEvent.click(within(setup).getByRole("checkbox", { name }));

  it("sends no setup fields when nothing is chosen", async () => {
    const fake = fakeApi(routes());
    const picker = await open();
    await setupOf(picker);
    await userEvent.selectOptions(await within(picker).findByLabelText("Owner team"), "Payments");
    await userEvent.click(within(picker).getByRole("button", { name: "Switch on acme/payments" }));
    const [post] = fake.find("POST", "/api/repositories");
    expect(post.body).toEqual({ project: "acme/payments", instance: "main", ownerTeam: teamPayments.id });
    await within(picker).findByRole("link", { name: "Open acme/payments" });
    expect(rowOf(picker, "acme/payments")).toHaveTextContent("Switched on · defaults · Open");
  });

  it("sends the chosen skills and built-in rules", async () => {
    const fake = fakeApi(routes());
    const picker = await open();
    const setup = await setupOf(picker);
    await expand(setup);
    await tick(setup, "Skill b");
    await tick(setup, "Built-in rule r1");
    await userEvent.click(within(picker).getByRole("button", { name: "Switch on acme/payments" }));
    const [post] = fake.find("POST", "/api/repositories");
    expect(post.body).toEqual({ project: "acme/payments", instance: "main", skills: ["a", "b"], builtInRules: ["r1"] });
    await within(picker).findByRole("link", { name: "Open acme/payments" });
    expect(rowOf(picker, "acme/payments")).toHaveTextContent("Switched on · 2 skills, 1 built-in rule · Open");
  });

  it("ticks the default skills and sends no skills field when they are unchanged", async () => {
    const fake = fakeApi(routes());
    const picker = await open();
    const setup = await setupOf(picker);
    await expand(setup);
    expect(within(setup).getByRole("checkbox", { name: "Skill a" })).toBeChecked();
    expect(within(setup).getByRole("checkbox", { name: "Skill b" })).not.toBeChecked();
    await userEvent.click(within(picker).getByRole("button", { name: "Switch on acme/payments" }));
    const [post] = fake.find("POST", "/api/repositories");
    expect(post.body).toEqual({ project: "acme/payments", instance: "main" });
    expect(post.body).not.toHaveProperty("skills");
  });

  it("sends the ticked skills in the library's order", async () => {
    const fake = fakeApi(routes());
    const picker = await open();
    const setup = await setupOf(picker);
    await expand(setup);
    await tick(setup, "Skill c");
    await tick(setup, "Skill b");
    await userEvent.click(within(picker).getByRole("button", { name: "Switch on acme/payments" }));
    const [post] = fake.find("POST", "/api/repositories");
    expect(post.body).toEqual({ project: "acme/payments", instance: "main", skills: ["a", "b", "c"] });
  });

  it("sends no skills field when the ticks are back to the default list", async () => {
    const fake = fakeApi(routes());
    const picker = await open();
    const setup = await setupOf(picker);
    await expand(setup);
    await tick(setup, "Skill b");
    await tick(setup, "Skill b");
    expect(within(setup).getByRole("checkbox", { name: "Skill b" })).not.toBeChecked();
    await userEvent.click(within(picker).getByRole("button", { name: "Switch on acme/payments" }));
    const [post] = fake.find("POST", "/api/repositories");
    expect(post.body).toEqual({ project: "acme/payments", instance: "main" });
    expect(post.body).not.toHaveProperty("skills");
  });

  it("does not show or read rule sets", async () => {
    const fake = fakeApi(routes({ sets: [ruleSet("x", true), ruleSet("y")] }));
    const picker = await open();
    const setup = await setupOf(picker);
    await expand(setup);
    expect(within(setup).queryByRole("group", { name: "Rule sets", hidden: true })).not.toBeInTheDocument();
    expect(fake.calls.filter((c) => c.url.includes("/api/rule-sets"))).toHaveLength(0);
    await userEvent.click(within(picker).getByRole("button", { name: "Switch on acme/payments" }));
    const [post] = fake.find("POST", "/api/repositories");
    expect(post.body).not.toHaveProperty("ruleSets");
  });

  it("one setup applies to every Switch on from the page", async () => {
    const fake = fakeApi(routes({ items: [offRow("acme/payments"), offRow("acme/tools")] }));
    const picker = await open();
    const setup = await setupOf(picker);
    await expand(setup);
    await tick(setup, "Skill b");
    await userEvent.click(within(picker).getByRole("button", { name: "Switch on acme/payments" }));
    await within(picker).findByRole("link", { name: "Open acme/payments" });
    const next = within(picker).getByRole("button", { name: "Switch on acme/tools" });
    await vi.waitFor(() => expect(next).toBeEnabled());
    await userEvent.click(next);
    await within(picker).findByRole("link", { name: "Open acme/tools" });
    expect(fake.find("POST", "/api/repositories").map((c) => c.body)).toEqual([
      { project: "acme/payments", instance: "main", skills: ["a", "b"] },
      { project: "acme/tools", instance: "main", skills: ["a", "b"] },
    ]);
    expect(rowOf(picker, "acme/payments")).toHaveTextContent("Switched on · 2 skills · Open");
    expect(rowOf(picker, "acme/tools")).toHaveTextContent("Switched on · 2 skills · Open");
  });

  it("with no default skills it is open, nothing is ticked, and Switch on is off with the reason", async () => {
    fakeApi(routes({ skills: [skill("a"), skill("b"), skill("c")] }));
    const picker = await open();
    const setup = await setupOf(picker);
    expect(within(setup).getByRole("button", { name: "Done" })).toHaveAttribute("aria-expanded", "true");
    expect(within(setup).getByRole("checkbox", { name: "Skill a" })).not.toBeChecked();
    expect(within(setup).getByText("No skill is enabled.")).toBeInTheDocument();
    const button = within(picker).getByRole("button", { name: "Switch on acme/payments" });
    expect(button).toBeDisabled();
    expect(button).toHaveAttribute("title", "Tick at least one skill in Review setup.");
    await tick(setup, "Skill a");
    expect(button).toBeEnabled();
    expect(button).not.toHaveAttribute("title");
  });

  it("turns Switch on off with the reason when the default skill is unticked, and on when ticked again", async () => {
    fakeApi(routes());
    const picker = await open();
    const setup = await setupOf(picker);
    await expand(setup);
    const button = within(picker).getByRole("button", { name: "Switch on acme/payments" });
    expect(button).toBeEnabled();
    await tick(setup, "Skill a");
    expect(button).toBeDisabled();
    expect(button).toHaveAttribute("title", "Tick at least one skill in Review setup.");
    await tick(setup, "Skill a");
    expect(button).toBeEnabled();
    expect(button).not.toHaveAttribute("title");
  });

  it("is folded with the default skills as chips when defaults exist", async () => {
    fakeApi(routes({ skills: [skill("a", true), skill("b", true), skill("c", true)] }));
    const picker = await open();
    const setup = await setupOf(picker);
    const edit = within(setup).getByRole("button", { name: "Edit" });
    expect(edit).toHaveAttribute("aria-expanded", "false");
    const chips = within(setup).getByRole("list", { name: "Chosen setup" });
    expect(within(chips).getAllByRole("listitem").map((c) => c.textContent)).toEqual(["Skill: a", "Skill: b", "Skill: c"]);
    expect(setup).toHaveTextContent("The default setup. It applies to every repository you switch on below.");
    expect(within(picker).queryByRole("note")).not.toBeInTheDocument();
    // The choices are hidden until the card is opened.
    const box = within(setup).getByRole("checkbox", { name: "Skill a", hidden: true });
    expect(box).not.toBeVisible();
    await userEvent.click(edit);
    expect(within(setup).getByRole("button", { name: "Done" })).toHaveAttribute("aria-expanded", "true");
    expect(within(setup).queryByRole("list", { name: "Chosen setup" })).not.toBeInTheDocument();
    expect(box).toBeVisible();
    expect(box).toBeChecked();
    expect(within(setup).getByRole("checkbox", { name: "Skill c" })).toBeChecked();
    expect(within(setup).getByText("3 of 3 enabled")).toBeInTheDocument();
  });

  it("keeps Switch on usable when the skills can't be read, and sends no skills", async () => {
    const fake = fakeApi({ ...routes(), "GET /api/skills": { status: 500, body: { error: "boom" } } });
    const picker = await open();
    const setup = within(picker).getByRole("region", { name: "Review setup" });
    expect(
      await within(setup).findByText("The skills can't be read now. A repository you switch on gets the default skills."),
    ).toBeInTheDocument();
    const button = within(picker).getByRole("button", { name: "Switch on acme/payments" });
    expect(button).toBeEnabled();
    await userEvent.click(button);
    const [post] = fake.find("POST", "/api/repositories");
    expect(post.body).toEqual({ project: "acme/payments", instance: "main" });
    expect(post.body).not.toHaveProperty("skills");
  });

  it("shows the built-in rules off line", async () => {
    const off = "The jobs image can't load only the chosen built-in rules.";
    fakeApi(routes({ off }));
    const picker = await open();
    const setup = await setupOf(picker);
    expect(await within(setup).findByText(off)).toBeInTheDocument();
  });

  it("the built-in rules off line turns text-bad when a rule is chosen", async () => {
    const off = "The jobs image can't load only the chosen built-in rules.";
    fakeApi(routes({ off }));
    const picker = await open();
    const setup = await setupOf(picker);
    expect(await within(setup).findByText(off)).not.toHaveClass("text-bad");
    await expand(setup);
    await tick(setup, "Built-in rule r1");
    expect(within(setup).getByText(off)).toHaveClass("text-bad");
  });

  it("a new instance drops the last error and the rows done", async () => {
    const extra = (project: string) => ({ ...offRow(project), instance: "extra" });
    fakeApi({
      ...routes({ items: [offRow("acme/payments"), offRow("acme/tools")] }),
      "GET /api/admin/instances": { body: [instanceGitLab, instanceDashboardGitLab] },
      "GET /api/admin/instances/extra/repositories?search=": {
        body: { items: [extra("acme/payments")], page: 1, hasMore: false, truncated: false, instanceOwner: "", builtInRulesOff: "" },
      },
      // acme/payments comes on; acme/tools can't be reached.
      "POST /api/repositories": (call: { body: unknown }) => {
        const { project } = call.body as { project: string };
        if (project === "acme/tools") return { status: 404, body: { error: "not found" } };
        return { status: 201, body: repoDetail({ ...repoPayments, project }) };
      },
    });
    const picker = await open();
    await userEvent.click(within(picker).getByRole("button", { name: "Switch on acme/payments" }));
    await within(picker).findByRole("link", { name: "Open acme/payments" });
    const tools = within(picker).getByRole("button", { name: "Switch on acme/tools" });
    await vi.waitFor(() => expect(tools).toBeEnabled());
    await userEvent.click(tools);
    expect(await within(picker).findByText(/can't reach this repository now/)).toBeInTheDocument();
    // The other instance has its own acme/payments: not switched on here.
    await userEvent.selectOptions(within(picker).getByLabelText("Instance"), "extra");
    expect(await within(picker).findByRole("button", { name: "Switch on acme/payments" })).toBeInTheDocument();
    expect(within(picker).queryByText("acme/tools")).not.toBeInTheDocument();
    expect(within(picker).queryByRole("link", { name: "Open acme/payments" })).not.toBeInTheDocument();
    expect(within(picker).queryByText(/can't reach this repository now/)).not.toBeInTheDocument();
  });

  it("Claim sends no setup", async () => {
    const fake = fakeApi({
      ...routes(),
      "GET /api/me": { body: maintainer },
      "GET /api/me/teams": { body: myTeams },
      "GET /api/repositories/available?instance=main&search=": {
        body: { items: [{ ...offRow("acme/payments"), state: "on" }], page: 1, hasMore: false, truncated: false, instanceOwner: "", builtInRulesOff: "" },
      },
      "POST /api/repositories/main/acme/payments/claim": { body: repoDetail(repoPayments, "maintainer") },
    });
    renderApp("/repos/add");
    const picker = await screen.findByRole("region", { name: "Add repository" });
    await userEvent.selectOptions(await within(picker).findByLabelText("Instance"), "main");
    await showAll(picker);
    const claim = await within(picker).findByRole("button", { name: "Claim acme/payments" });
    const setup = await setupOf(picker);
    await expand(setup);
    await tick(setup, "Skill b");
    await tick(setup, "Built-in rule r1");
    await userEvent.click(claim);
    const [post] = fake.find("POST", "/api/repositories/main/acme/payments/claim");
    expect(post.body).toEqual({ team: myTeams[0].id });
    expect(fake.find("POST", "/api/repositories")).toHaveLength(0);
    await within(picker).findByRole("link", { name: "Open acme/payments" });
    expect(rowOf(picker, "acme/payments")).toHaveTextContent("Claimed · Open");
  });

  it("a refused setup shows the error and keeps the row's button", async () => {
    const message = 'skills: "a" is not in the library';
    fakeApi({ ...routes(), "POST /api/repositories": { status: 400, body: { error: message } } });
    const picker = await open();
    const setup = await setupOf(picker);
    await expand(setup);
    await tick(setup, "Skill b");
    await userEvent.click(within(picker).getByRole("button", { name: "Switch on acme/payments" }));
    expect(await within(picker).findByText(message)).toBeInTheDocument();
    expect(within(picker).getByRole("button", { name: "Switch on acme/payments" })).toBeInTheDocument();
    expect(within(picker).queryByRole("link", { name: "Open acme/payments" })).not.toBeInTheDocument();
  });
});

describe("Add repository: several at once", () => {
  const skill = (name: string, inDefaults = false) => ({ ...skillWritten, name, inDefaults });
  const row = (project: string, state: "off" | "paused" | "on" = "off", ownerTeam = "") => ({
    instance: "main",
    project,
    platform: "gitlab",
    state,
    ownerTeam,
    config: false,
  });
  const page = (items: unknown[]) => ({ items, page: 1, hasMore: false, truncated: false, instanceOwner: "", builtInRulesOff: "" });
  const lost = "The review bot can't reach this repository now.";
  // created answers a Switch on with the repository the request named.
  const created = (call: Call): Reply => ({
    status: 201,
    body: repoDetail({ ...repoPayments, project: (call.body as { project: string }).project }),
  });
  const projectOf = (call: Call) => (call.body as { project: string }).project;
  // routes are an admin's, on instance main with the off rows group/a,
  // group/b and group/c, and skill a the default.
  const routes = ({
    items = [row("group/a"), row("group/b"), row("group/c")],
    skills = [skill("a", true), skill("b")],
    post = created,
  }: {
    items?: unknown[];
    skills?: unknown[];
    post?: (call: Call) => Reply | Promise<Reply>;
  } = {}) => ({
    "GET /api/me": { body: operator },
    "GET /api/admin/instances": { body: [instanceGitLab] },
    "GET /api/teams": { body: [teamPayments, teamEmpty] },
    "GET /api/skills": { body: skills },
    "GET /api/built-in-rules": { body: [{ name: "r1", paths: ["r1/**"], rule: "Check r1." }] },
    "GET /api/admin/instances/main/repositories?search=": { body: page(items) },
    "POST /api/repositories": post,
  });
  // holdFirst answers the first Switch on only when release is called, and
  // the others at once.
  const holdFirst = () => {
    let release: (() => void) | undefined;
    let first = true;
    const post = (call: Call): Reply | Promise<Reply> => {
      if (!first) return created(call);
      first = false;
      return new Promise<Reply>((resolve) => {
        release = () => resolve(created(call));
      });
    };
    return { post, release: () => release?.() };
  };
  // open shows the page with instance main chosen and its list read.
  const open = async () => {
    renderApp("/repos/add");
    const picker = await screen.findByRole("region", { name: "Add repository" });
    await userEvent.selectOptions(await within(picker).findByLabelText("Instance"), "main");
    await within(picker).findByRole("checkbox", { name: "Select group/a" });
    return picker;
  };
  // setupOf is the Review setup card once the skills are read, opened.
  const setupOf = async (picker: HTMLElement) => {
    const setup = within(picker).getByRole("region", { name: "Review setup" });
    await within(setup).findByRole("checkbox", { name: "Skill a", hidden: true });
    const edit = within(setup).queryByRole("button", { name: "Edit" });
    if (edit) await userEvent.click(edit);
    return setup;
  };
  const barOf = (picker: HTMLElement) => within(picker).getByRole("group", { name: "Selected repositories" });
  const tickRow = (picker: HTMLElement, project: string) => userEvent.click(within(picker).getByRole("checkbox", { name: `Select ${project}` }));
  // press waits for the bar's button to be usable (the skills are read), then presses it.
  const press = async (bar: HTMLElement, name: string) => {
    const button = within(bar).getByRole("button", { name });
    await vi.waitFor(() => expect(button).toBeEnabled());
    await userEvent.click(button);
  };

  it("switches on the ticked rows one at a time with the setup at the press", async () => {
    const hold = holdFirst();
    const fake = fakeApi(routes({ post: hold.post }));
    const picker = await open();
    const setup = await setupOf(picker);
    await userEvent.selectOptions(await within(picker).findByLabelText("Owner team"), "Payments");
    const bar = barOf(picker);
    expect(within(bar).getByText("0 selected")).toBeInTheDocument();
    expect(within(bar).getByRole("button", { name: "Switch on 0" })).toBeDisabled();
    await tickRow(picker, "group/a");
    await tickRow(picker, "group/c");
    expect(within(bar).getByText("2 selected")).toBeInTheDocument();
    await press(bar, "Switch on 2");
    await vi.waitFor(() => expect(fake.find("POST", "/api/repositories")).toHaveLength(1));
    // A change to the setup or the owner team while it runs is not sent.
    await userEvent.click(within(setup).getByRole("checkbox", { name: "Skill b" }));
    await userEvent.selectOptions(within(picker).getByLabelText("Owner team"), "None");
    hold.release();
    await within(picker).findByRole("link", { name: "Open group/c" });
    expect(fake.find("POST", "/api/repositories").map((c) => c.body)).toEqual([
      { project: "group/a", instance: "main", ownerTeam: teamPayments.id },
      { project: "group/c", instance: "main", ownerTeam: teamPayments.id },
    ]);
    expect(rowOf(picker, "group/a")).toHaveTextContent("Switched on · defaults · Open");
    expect(rowOf(picker, "group/c")).toHaveTextContent("Switched on · defaults · Open");
    expect(await within(bar).findByText("2 switched on")).toBeInTheDocument();
    // The done rows have no checkbox; the one not ticked keeps its own.
    expect(within(picker).queryByRole("checkbox", { name: "Select group/a" })).not.toBeInTheDocument();
    expect(within(picker).queryByRole("checkbox", { name: "Select group/c" })).not.toBeInTheDocument();
    expect(within(picker).getByRole("checkbox", { name: "Select group/b" })).not.toBeChecked();
  });

  it("keeps a failed row ticked with its error, and the button retries only it", async () => {
    const fake = fakeApi(
      routes({ post: (call) => (projectOf(call) === "group/b" ? { status: 404, body: { error: "not found" } } : created(call)) }),
    );
    const picker = await open();
    const bar = barOf(picker);
    await userEvent.click(within(bar).getByRole("checkbox", { name: "Select all shown" }));
    await press(bar, "Switch on 3");
    expect(await within(bar).findByText("2 switched on, 1 failed · 1 selected")).toBeInTheDocument();
    const b = rowOf(picker, "group/b");
    expect(within(b).getByText(lost)).toHaveClass("text-bad");
    expect(within(b).getByRole("checkbox", { name: "Select group/b" })).toBeChecked();
    expect(within(b).getByRole("button", { name: "Switch on group/b" })).toBeEnabled();
    expect(within(picker).queryByText("not found")).not.toBeInTheDocument();
    await press(bar, "Switch on 1");
    expect(await within(bar).findByText("0 switched on, 1 failed · 1 selected")).toBeInTheDocument();
    expect(fake.find("POST", "/api/repositories").map(projectOf)).toEqual(["group/a", "group/b", "group/c", "group/b"]);
  });

  it("says 0 switched on, 3 failed when every row fails", async () => {
    fakeApi(routes({ post: () => ({ status: 502, body: { error: "could not ask GitLab" } }) }));
    const picker = await open();
    const bar = barOf(picker);
    await userEvent.click(within(bar).getByRole("checkbox", { name: "Select all shown" }));
    await press(bar, "Switch on 3");
    expect(await within(bar).findByText("0 switched on, 3 failed · 3 selected")).toBeInTheDocument();
    for (const project of ["group/a", "group/b", "group/c"]) {
      const r = rowOf(picker, project);
      expect(within(r).getByText("could not ask GitLab")).toBeInTheDocument();
      expect(within(r).getByRole("checkbox", { name: `Select ${project}` })).toBeChecked();
    }
    expect(within(picker).queryByRole("link", { name: /^Open / })).not.toBeInTheDocument();
    expect(within(bar).getByRole("button", { name: "Switch on 3" })).toBeEnabled();
  });

  it("Select all shown ticks only the rows that can be switched on", async () => {
    fakeApi(routes({ items: [row("group/a"), row("group/on", "on", "Payments"), row("group/paused", "paused"), row("group/c")] }));
    const picker = await open();
    await showAll(picker);
    await within(picker).findByText("group/on");
    expect(within(picker).queryByRole("checkbox", { name: "Select group/on" })).not.toBeInTheDocument();
    expect(within(picker).queryByRole("checkbox", { name: "Select group/paused" })).not.toBeInTheDocument();
    const bar = barOf(picker);
    const all = within(bar).getByRole("checkbox", { name: "Select all shown" });
    await userEvent.click(all);
    expect(all).toBeChecked();
    expect(within(picker).getByRole("checkbox", { name: "Select group/a" })).toBeChecked();
    expect(within(picker).getByRole("checkbox", { name: "Select group/c" })).toBeChecked();
    expect(within(bar).getByText("2 selected")).toBeInTheDocument();
    expect(within(bar).getByRole("button", { name: "Switch on 2" })).toBeInTheDocument();
    await userEvent.click(all);
    expect(within(bar).getByText("0 selected")).toBeInTheDocument();
    expect(within(picker).getByRole("checkbox", { name: "Select group/a" })).not.toBeChecked();
  });

  it("is off with nothing selected, and with no skill ticked says why", async () => {
    fakeApi(routes({ skills: [skill("a"), skill("b")] }));
    const picker = await open();
    const setup = await setupOf(picker);
    const bar = barOf(picker);
    expect(within(bar).getByText("Tick at least one skill in Review setup.")).toHaveClass("text-bad");
    expect(within(bar).getByRole("button", { name: "Switch on 0" })).toBeDisabled();
    await tickRow(picker, "group/a");
    await tickRow(picker, "group/b");
    const button = within(bar).getByRole("button", { name: "Switch on 2" });
    expect(button).toBeDisabled();
    expect(button).toHaveAttribute("title", "Tick at least one skill in Review setup.");
    await userEvent.click(within(setup).getByRole("checkbox", { name: "Skill a" }));
    expect(button).toBeEnabled();
    expect(button).not.toHaveAttribute("title");
    expect(within(bar).queryByText("Tick at least one skill in Review setup.")).not.toBeInTheDocument();
    // With the ticks gone it is off again.
    await tickRow(picker, "group/a");
    await tickRow(picker, "group/b");
    expect(within(bar).getByRole("button", { name: "Switch on 0" })).toBeDisabled();
  });

  it("shows Waiting and Switching on…, and turns every row button off, while a group runs", async () => {
    const hold = holdFirst();
    fakeApi(routes({ post: hold.post }));
    const picker = await open();
    const bar = barOf(picker);
    await tickRow(picker, "group/a");
    await tickRow(picker, "group/b");
    await press(bar, "Switch on 2");
    expect(await within(bar).findByText("Switching on 1 of 2…")).toBeInTheDocument();
    expect(within(rowOf(picker, "group/a")).getByText("Switching on…")).toBeInTheDocument();
    expect(within(rowOf(picker, "group/b")).getByText("Waiting")).toBeInTheDocument();
    expect(within(picker).queryByRole("button", { name: "Switch on group/a" })).not.toBeInTheDocument();
    expect(within(picker).queryByRole("button", { name: "Switch on group/b" })).not.toBeInTheDocument();
    expect(within(picker).getByRole("button", { name: "Switch on group/c" })).toBeDisabled();
    expect(within(bar).getByRole("button", { name: "Switch on 2" })).toBeDisabled();
    expect(within(picker).getByRole("checkbox", { name: "Select group/c" })).toBeDisabled();
    hold.release();
    expect(await within(bar).findByText("2 switched on")).toBeInTheDocument();
    expect(rowOf(picker, "group/a")).toHaveTextContent("Switched on · defaults · Open");
    expect(rowOf(picker, "group/b")).toHaveTextContent("Switched on · defaults · Open");
    expect(within(picker).getByRole("button", { name: "Switch on group/c" })).toBeEnabled();
    expect(within(picker).getByRole("checkbox", { name: "Select group/c" })).toBeEnabled();
  });

  it("stops the rest of the group when the page is left", async () => {
    const hold = holdFirst();
    const fake = fakeApi(routes({ post: hold.post }));
    renderApp("/repos/add");
    const picker = await screen.findByRole("region", { name: "Add repository" });
    await userEvent.selectOptions(await within(picker).findByLabelText("Instance"), "main");
    await within(picker).findByRole("checkbox", { name: "Select group/a" });
    await tickRow(picker, "group/a");
    await tickRow(picker, "group/b");
    await press(barOf(picker), "Switch on 2");
    await vi.waitFor(() => expect(fake.find("POST", "/api/repositories")).toHaveLength(1));
    // Leave for Repositories, then let the first answer come.
    await userEvent.click(screen.getByRole("link", { name: "← Repositories" }));
    await vi.waitFor(() => expect(location()).toHaveTextContent(/^\/repos$/));
    await act(async () => hold.release());
    await act(async () => new Promise<void>((r) => setTimeout(r, 50)));
    expect(fake.find("POST", "/api/repositories").map(projectOf)).toEqual(["group/a"]);
  });

  it("a maintainer's bar says Onboard N and needs an owner team", async () => {
    const second = { ...myTeams[1], id: 9, name: "Core", role: "maintainer" as const };
    const fake = fakeApi({
      ...routes(),
      "GET /api/me": { body: maintainer },
      "GET /api/repositories": { body: [repoWidgets] },
      "GET /api/me/teams": { body: [myTeams[0], second, myTeams[1]] },
      "GET /api/repositories/available?instance=main&search=": { body: page([row("group/a")]) },
    });
    const picker = await open();
    await setupOf(picker);
    const bar = barOf(picker);
    await tickRow(picker, "group/a");
    const button = within(bar).getByRole("button", { name: "Onboard 1" });
    expect(button).toBeDisabled();
    await userEvent.selectOptions(await within(picker).findByLabelText("Owner team"), "Core");
    expect(button).toBeEnabled();
    await userEvent.click(button);
    await within(picker).findByRole("link", { name: "Open group/a" });
    expect(fake.find("POST", "/api/repositories").map((c) => c.body)).toEqual([{ project: "group/a", instance: "main", ownerTeam: 9 }]);
    expect(await within(bar).findByText("1 switched on")).toBeInTheDocument();
  });

  it("a new instance clears the selection, the row errors and the summary", async () => {
    const extra = (project: string) => ({ ...row(project), instance: "extra" });
    fakeApi({
      ...routes({ post: (call) => (projectOf(call) === "group/b" ? { status: 404, body: { error: "not found" } } : created(call)) }),
      "GET /api/admin/instances": { body: [instanceGitLab, instanceDashboardGitLab] },
      "GET /api/admin/instances/extra/repositories?search=": { body: page([extra("group/a"), extra("group/b")]) },
    });
    const picker = await open();
    await tickRow(picker, "group/a");
    await tickRow(picker, "group/b");
    await press(barOf(picker), "Switch on 2");
    expect(await within(barOf(picker)).findByText("1 switched on, 1 failed · 1 selected")).toBeInTheDocument();
    expect(within(rowOf(picker, "group/b")).getByText(lost)).toBeInTheDocument();
    await userEvent.selectOptions(within(picker).getByLabelText("Instance"), "extra");
    const a = await within(picker).findByRole("checkbox", { name: "Select group/a" });
    expect(a).not.toBeChecked();
    expect(within(picker).getByRole("checkbox", { name: "Select group/b" })).not.toBeChecked();
    const bar = barOf(picker);
    expect(within(bar).getByText("0 selected")).toBeInTheDocument();
    expect(within(bar).queryByText(/switched on/)).not.toBeInTheDocument();
    expect(within(picker).queryByText(lost)).not.toBeInTheDocument();
  });
});
