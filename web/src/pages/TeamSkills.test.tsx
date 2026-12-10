import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { TeamPageView } from "../api";
import { fakeApi } from "../test/fakeApi";
import { librarySkills, maintainer, myTeams, skillWritten, teamPagePayments, teamSkillWrittenDetail, teamSkills, viewer } from "../test/fixtures";
import { renderApp } from "../test/render";

afterEach(() => vi.unstubAllGlobals());

const page = (role: "viewer" | "maintainer"): TeamPageView => ({ ...teamPagePayments, team: { id: 1, name: "Payments" }, role });

const routes = (role: "viewer" | "maintainer") => ({
  "GET /api/me": { body: role === "viewer" ? viewer : maintainer },
  "GET /api/me/teams": { body: myTeams },
  "GET /api/teams/1": { body: page(role) },
  "GET /api/teams/1/skills": { body: teamSkills },
  "GET /api/skills": { body: librarySkills },
});

describe("Team skills", () => {
  it("a maintainer sees the team's skills and the buttons", async () => {
    fakeApi(routes("maintainer"));
    renderApp("/teams/1?tab=skills");
    await screen.findByRole("link", { name: "payments-rules" });
    expect(screen.getByRole("link", { name: "lint" })).toHaveAttribute("href", "/teams/1/skills/view/lint");
    expect(screen.getByRole("link", { name: "New skill" })).toHaveAttribute("href", "/teams/1/skills/new");
    expect(screen.getByRole("button", { name: "Copy from library" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Install from git" })).toHaveAttribute("href", "/teams/1/skills/install");
    expect(screen.getByRole("link", { name: "Check for updates" })).toHaveAttribute("href", "/teams/1/skills/updates?skill=lint");
  });

  it("a viewer sees the skills and no buttons, and a read-only editor", async () => {
    fakeApi({ ...routes("viewer"), "GET /api/teams/1/skills/payments-rules": { body: teamSkillWrittenDetail } });
    renderApp("/teams/1?tab=skills");
    // The team page says the role, which decides the buttons: wait for it,
    // so the checks below can't pass before it is read.
    await screen.findByRole("heading", { name: "Payments" });
    expect(screen.getByText("Your role: viewer")).toBeInTheDocument();
    await screen.findByRole("link", { name: "payments-rules" });
    for (const n of ["New skill", "Install from git", "Check for updates", "Edit"]) {
      expect(screen.queryByRole("link", { name: n })).not.toBeInTheDocument();
    }
    expect(screen.queryByRole("button", { name: "Copy from library" })).not.toBeInTheDocument();
    // The editor, opened from the list, has the team page already read.
    await userEvent.click(screen.getByRole("link", { name: "payments-rules" }));
    await screen.findByRole("region", { name: "Skill text" });
    expect(screen.queryByRole("form", { name: "Edit skill" })).not.toBeInTheDocument();
  });

  it("saving a new skill posts to the team's skills, with no addToDefaults", async () => {
    const fake = fakeApi({ ...routes("maintainer"), "POST /api/teams/1/skills": { status: 201, body: {} } });
    renderApp("/teams/1/skills/new");
    await screen.findByRole("heading", { name: "New skill" });
    expect(screen.queryByText("Add to default skills")).not.toBeInTheDocument();
    await userEvent.type(screen.getByLabelText("Name"), "money");
    await userEvent.type(screen.getByLabelText("Skill text"), "Check money.");
    await userEvent.click(screen.getByRole("button", { name: "Create skill" }));
    await screen.findByRole("tabpanel");
    expect(fake.find("POST", "/api/teams/1/skills")[0].body).toEqual({ name: "money", content: "Check money." });
  });

  it("Copy from library posts the name to the team's library-skills route", async () => {
    const fake = fakeApi({
      ...routes("maintainer"),
      "GET /api/skills": { body: [{ ...skillWritten, name: "lint" }] },
      "POST /api/teams/1/library-skills/lint/copy": { status: 201, body: {} },
    });
    renderApp("/teams/1?tab=skills");
    await userEvent.click(await screen.findByRole("button", { name: "Copy from library" }));
    const form = await screen.findByRole("form", { name: "Copy from library" });
    await within(form).findByRole("option", { name: "lint" });
    await userEvent.click(within(form).getByRole("button", { name: "Copy skill" }));
    await vi.waitFor(() => expect(fake.find("POST", "/api/teams/1/library-skills/lint/copy")).toHaveLength(1));
    expect(fake.find("POST", "/api/teams/1/library-skills/lint/copy")[0].body).toEqual({ name: "lint" });
  });

  it("a write to the team's skills reads the repository pages again", async () => {
    fakeApi({
      ...routes("maintainer"),
      "GET /api/skills": { body: [{ ...skillWritten, name: "lint" }] },
      "POST /api/teams/1/library-skills/lint/copy": { status: 201, body: {} },
    });
    const { client } = renderApp("/teams/1?tab=skills");
    const spy = vi.spyOn(client, "invalidateQueries");
    await userEvent.click(await screen.findByRole("button", { name: "Copy from library" }));
    const form = await screen.findByRole("form", { name: "Copy from library" });
    await within(form).findByRole("option", { name: "lint" });
    await userEvent.click(within(form).getByRole("button", { name: "Copy skill" }));
    await vi.waitFor(() => expect(spy).toHaveBeenCalledWith({ queryKey: ["repo"] }));
  });

  it("the team's install page has no default box and starts a read of the team", async () => {
    const fake = fakeApi({ ...routes("maintainer"), "POST /api/teams/1/skill-fetches": { status: 202, body: { id: "f1" } } });
    renderApp("/teams/1/skills/install");
    await screen.findByRole("heading", { name: "Install from git" });
    expect(screen.getByText(/every member of the team/)).toBeInTheDocument();
    expect(screen.queryByText("Add to default skills")).not.toBeInTheDocument();
    await userEvent.click(screen.getByLabelText("A public URL"));
    await userEvent.type(screen.getByLabelText("URL"), "https://example.com/skills.git");
    await userEvent.type(screen.getByLabelText("Branch or tag"), "main");
    await userEvent.click(screen.getByRole("button", { name: "Read skills" }));
    await vi.waitFor(() => expect(fake.find("POST", "/api/teams/1/skill-fetches")).toHaveLength(1));
    expect(fake.find("POST", "/api/teams/1/skill-fetches")[0].body).toMatchObject({ url: "https://example.com/skills.git", ref: "main", purpose: "install" });
  });
});
