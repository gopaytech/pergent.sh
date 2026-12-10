import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { TeamPageView, UserView } from "../api";
import { fakeApi } from "../test/fakeApi";
import { maintainer, myTeams, ssoAdmin, teamModelsPayments, teamPagePayments, chainTeam, viewer } from "../test/fixtures";
import { renderApp } from "../test/render";

// Remove saves at once, so it asks first: the tests answer yes unless one
// says otherwise.
beforeEach(() => {
  vi.spyOn(window, "confirm").mockReturnValue(true);
});
afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

const asAdmin: TeamPageView = { ...teamPagePayments, role: "admin", canEdit: true, canManageMembers: true };

const account = (id: number, username: string, kind: UserView["kind"] = "sso"): UserView => ({
  id,
  kind,
  username,
  email: `${username}@example.com`,
  role: "user",
  invited: false,
  lastSignInAt: null,
  waiting: false,
  teams: [],
});
const accounts: UserView[] = [
  account(11, "ana"),
  account(12, "bo"),
  account(20, "dev-one"),
  account(21, "Dev-Two"),
  account(22, "carol"),
  account(23, "root", "password"),
];

const routes = (me = ssoAdmin, page: TeamPageView = asAdmin) => ({
  "GET /api/me": { body: me },
  "GET /api/me/teams": { body: myTeams },
  "GET /api/teams/2": { body: page },
  "GET /api/teams/2/models": { body: teamModelsPayments },
  "GET /api/teams/2/chain": { body: chainTeam },
  "GET /api/users": { body: accounts },
  "POST /api/teams/2/members": { status: 201, body: [] },
  "PUT /api/teams/2/members/11": { body: [] },
  "PUT /api/teams/2/members/12": { body: [] },
  "DELETE /api/teams/2/members/11": { body: [] },
  "DELETE /api/teams/2/members/12": { body: [] },
});

const asMaintainer: TeamPageView = { ...teamPagePayments, canEdit: false, canManageMembers: true };
const asViewer: TeamPageView = { ...teamPagePayments, role: "viewer", canEdit: false, canManageMembers: false };

describe("Team Members tab", () => {
  it("a viewer sees usernames and roles, no controls, and no account list is read", async () => {
    const fake = fakeApi(routes(viewer, asViewer));
    renderApp("/teams/2?tab=members");
    const list = await screen.findByRole("region", { name: "Team members" });
    expect(within(list).getByText("ana")).toBeInTheDocument();
    expect(within(list).getByText("maintainer")).toBeInTheDocument();
    expect(within(list).getByText("bo")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Add member" })).not.toBeInTheDocument();
    expect(screen.queryByRole("combobox")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /^Remove / })).not.toBeInTheDocument();
    expect(fake.calls.filter((c) => c.url === "/api/users")).toHaveLength(0);
  });

  it("Add member lists nothing until typed, then the matching SSO accounts not on the team, at most 10", async () => {
    const many = Array.from({ length: 12 }, (_, i) => account(100 + i, `dev-many-${i}`));
    const fake = fakeApi({ ...routes(), "GET /api/users": { body: [...accounts, ...many] } });
    renderApp("/teams/2?tab=members");
    await userEvent.click(await screen.findByRole("button", { name: "Add member" }));
    const picker = screen.getByRole("region", { name: "Add member" });
    expect(within(picker).queryByRole("button", { name: /^Add dev/ })).not.toBeInTheDocument();
    await userEvent.type(within(picker).getByRole("searchbox", { name: "Search" }), "DEV");
    expect(await within(picker).findByRole("button", { name: "Add dev-one" })).toBeInTheDocument();
    expect(within(picker).getByRole("button", { name: "Add Dev-Two" })).toBeInTheDocument();
    expect(within(picker).getAllByRole("button", { name: /^Add / })).toHaveLength(10);
    // ana is on the team, root is a password account, carol does not match.
    await userEvent.clear(within(picker).getByRole("searchbox", { name: "Search" }));
    await userEvent.type(within(picker).getByRole("searchbox", { name: "Search" }), "a");
    expect(within(picker).queryByRole("button", { name: "Add ana" })).not.toBeInTheDocument();
    expect(within(picker).queryByRole("button", { name: "Add root" })).not.toBeInTheDocument();
    expect(within(picker).getByRole("button", { name: "Add carol" })).toBeInTheDocument();
    expect(fake.find("GET", "/api/users")).toHaveLength(1);
  });

  it("an admin's search adds through the member route", async () => {
    const fake = fakeApi(routes());
    renderApp("/teams/2?tab=members");
    await userEvent.click(await screen.findByRole("button", { name: "Add member" }));
    const picker = screen.getByRole("region", { name: "Add member" });
    await userEvent.type(within(picker).getByRole("searchbox", { name: "Search" }), "carol");
    await userEvent.click(await within(picker).findByRole("button", { name: "Add carol" }));
    await vi.waitFor(() => expect(fake.find("POST", "/api/teams/2/members")).toHaveLength(1));
    expect(fake.find("POST", "/api/teams/2/members")[0].body).toEqual({ email: "carol@example.com", role: "viewer" });
    expect(fake.find("PUT", "/api/teams/2")).toHaveLength(0);
  });

  it("a maintainer adds by email, with a role, and no account list is read", async () => {
    const fake = fakeApi(routes(maintainer, asMaintainer));
    renderApp("/teams/2?tab=members");
    await userEvent.type(await screen.findByLabelText("Add by email"), "bob@example.com");
    await userEvent.selectOptions(screen.getByRole("combobox", { name: "Role of the new member" }), "maintainer");
    await userEvent.click(screen.getByRole("button", { name: "Add email" }));
    await vi.waitFor(() => expect(fake.find("POST", "/api/teams/2/members")).toHaveLength(1));
    expect(fake.find("POST", "/api/teams/2/members")[0].body).toEqual({ email: "bob@example.com", role: "maintainer" });
    expect(fake.find("GET", "/api/users")).toHaveLength(0);
    expect(screen.queryByRole("button", { name: "Add member" })).not.toBeInTheDocument();
    await vi.waitFor(() => expect(screen.getByLabelText("Add by email")).toHaveValue(""));
  });

  it("a maintainer changes a role and removes a member", async () => {
    const fake = fakeApi(routes(maintainer, asMaintainer));
    renderApp("/teams/2?tab=members");
    const list = await screen.findByRole("region", { name: "Team members" });
    await userEvent.selectOptions(within(list).getByRole("combobox", { name: "Role of ana" }), "viewer");
    await vi.waitFor(() => expect(fake.find("PUT", "/api/teams/2/members/11")).toHaveLength(1));
    expect(fake.find("PUT", "/api/teams/2/members/11")[0].body).toEqual({ role: "viewer" });
    await userEvent.click(within(list).getByRole("button", { name: "Remove ana" }));
    await vi.waitFor(() => expect(fake.find("DELETE", "/api/teams/2/members/11")).toHaveLength(1));
    expect(fake.find("PUT", "/api/teams/2")).toHaveLength(0);
  });

  it("the server's refusal is shown", async () => {
    fakeApi({
      ...routes(maintainer, asMaintainer),
      "POST /api/teams/2/members": { status: 403, body: { error: "this email may not sign in: ask an admin" } },
    });
    renderApp("/teams/2?tab=members");
    await userEvent.type(await screen.findByLabelText("Add by email"), "bad@outside.test");
    await userEvent.click(screen.getByRole("button", { name: "Add email" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("this email may not sign in: ask an admin");
    expect(screen.getByLabelText("Add by email")).toHaveValue("bad@outside.test");
  });
});

describe("TeamMembers: Remove asks first", () => {
  it("removes nobody when the question is answered no", async () => {
    vi.mocked(window.confirm).mockReturnValue(false);
    const fake = fakeApi(routes());
    renderApp("/teams/2?tab=members");
    const list = await screen.findByRole("region", { name: "Team members" });
    await userEvent.click(within(list).getByRole("button", { name: "Remove ana" }));
    expect(window.confirm).toHaveBeenCalledWith("Remove ana from this team? They lose the access it gives them now.");
    expect(fake.find("DELETE", "/api/teams/2/members/11")).toHaveLength(0);
  });
});
