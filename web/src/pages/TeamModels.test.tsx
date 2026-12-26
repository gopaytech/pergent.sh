import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";

import { paths, type ChainView, type TeamModelsView } from "../api";
import { fakeApi } from "../test/fakeApi";
import {
  chainGlobal,
  chainTeam,
  choice,
  entryConfig,
  entrySonnet,
  entryTeamQwen,
  maintainer,
  myTeams,
  ssoAdmin,
  teamLimitsPayments,
  teamModelQwen,
  teamModelsPayments,
  teamPagePayments,
  viewer,
} from "../test/fixtures";
import { renderApp } from "../test/render";

afterEach(() => vi.unstubAllGlobals());

const routes = (me = maintainer, models: TeamModelsView = teamModelsPayments, chain: ChainView = chainTeam) => ({
  "GET /api/me": { body: me },
  "GET /api/me/teams": { body: myTeams },
  "GET /api/teams/2": { body: { ...teamPagePayments, role: models.role } },
  "GET /api/teams/2/models": { body: models },
  "GET /api/teams/2/chain": { body: chain },
  "GET /api/teams/2/security/chain": { body: { ...chainTeam, source: "chain" as const } },
  "GET /api/teams/2/limits": { body: teamLimitsPayments },
});

// What a viewer of Payments is sent: no base URL, no edit, a read-only chain.
const asViewer: TeamModelsView = { ...teamModelsPayments, role: "viewer", canEdit: false, models: [{ ...teamModelQwen, baseURL: "" }] };
const readOnlyChain: ChainView = { ...chainTeam, readOnly: true, choices: [] };

const entry = (name: string) => screen.findByRole("group", { name });

describe("MyTeams", () => {
  it("says so when the session is on no team", async () => {
    fakeApi({ ...routes(ssoAdmin), "GET /api/me/teams": { body: [] } });
    renderApp("/teams");
    expect(await screen.findByText("You are on no team yet, so you see no repositories. Ask an admin to add you to one.")).toBeInTheDocument();
  });
});

describe("TeamModels", () => {
  it("names the cards Model list and Review models, with the help line", async () => {
    fakeApi(routes());
    renderApp("/teams/2?tab=models", { unfolded: true });
    const list = await screen.findByRole("region", { name: "Model list" });
    const review = await screen.findByRole("region", { name: "Review models" });
    expect(review).toHaveTextContent("Tried in order. If one fails or hits its limit, the next one is used.");
    expect(list).not.toHaveTextContent("Tried in order");
  });

  it("folds its cards in order: Model list open, Review models and Security scan folded, each with its title alone", async () => {
    fakeApi(routes());
    renderApp("/teams/2?tab=models");
    const list = await screen.findByRole("region", { name: "Model list" });
    const review = await screen.findByRole("region", { name: "Review models" });
    const scan = await screen.findByRole("region", { name: "Security scan" });
    expect(list.nextElementSibling).toBe(review);
    expect(review.nextElementSibling).toBe(scan);
    const listHead = within(list).getByRole("button", { name: /Model list/ });
    const reviewHead = within(review).getByRole("button", { name: /Review models/ });
    expect(listHead).toHaveAttribute("aria-expanded", "true");
    expect(reviewHead).toHaveAttribute("aria-expanded", "false");
    const scanHead = within(scan).getByRole("button", { name: /Security scan/ });
    expect(scanHead).toHaveAttribute("aria-expanded", "false");
    // The lists are read (the folded cards hold them), and no title counts
    // the models or names them.
    await within(review).findAllByText("Claude Sonnet");
    await within(scan).findAllByText("Claude Sonnet");
    expect(listHead).toHaveTextContent(/^Model list$/);
    expect(reviewHead).toHaveTextContent(/^Review models$/);
    expect(scanHead).toHaveTextContent(/^Security scan$/);
    // The Add model button stays beside the title.
    expect(within(list).getByRole("button", { name: "Add model" })).toBeInTheDocument();
  });

  it("adds a model inside the Model list, with no card Add a model", async () => {
    fakeApi(routes());
    renderApp("/teams/2?tab=models");
    const list = await screen.findByRole("region", { name: "Model list" });
    expect(screen.queryByRole("form", { name: "Add a model" })).not.toBeInTheDocument();
    await userEvent.click(within(list).getByRole("button", { name: "Add model" }));
    const form = within(screen.getByRole("region", { name: "Model list" })).getByRole("form", { name: "Add a model" });
    expect(screen.queryByRole("region", { name: "Add a model" })).toBeNull();
    await userEvent.click(within(form).getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("form", { name: "Add a model" })).not.toBeInTheDocument();
  });

  it("shows the source badge of Review models: custom when own", async () => {
    fakeApi(routes());
    renderApp("/teams/2?tab=models", { unfolded: true });
    const own = await screen.findByRole("region", { name: "Review models" });
    expect(await within(own).findByText("custom")).toBeInTheDocument();
    expect(within(own).queryByText(/^team /)).toBeNull();
  });

  it("shows no source badge while the team uses the global models: it is the normal case", async () => {
    const none: ChainView = { ...chainGlobal, scope: "team", entries: [entryConfig, entrySonnet], choices: [] };
    fakeApi(routes(maintainer, teamModelsPayments, none));
    renderApp("/teams/2?tab=models", { unfolded: true });
    const card = await screen.findByRole("region", { name: "Review models" });
    expect(await within(card).findByText(/This team has no models of its own/)).toBeInTheDocument();
    expect(within(card).queryByText("global")).toBeNull();
    expect(within(card).queryByText("custom")).toBeNull();
    expect(within(card).queryByText(/^team /)).toBeNull();
  });

  it("hides changes from a member who is not a maintainer", async () => {
    const none: ChainView = { ...chainGlobal, scope: "team", readOnly: true, choices: [] };
    fakeApi(routes(viewer, asViewer, none));
    renderApp("/teams/2?tab=models", { unfolded: true });
    const review = await screen.findByRole("region", { name: "Review models" });
    await within(review).findByText("This team has no models of its own: its repositories use the global review models.");
    expect(screen.queryByRole("button", { name: "Add model" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Clear" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Set team models" })).not.toBeInTheDocument();
  });

  it("puts Security scan right after Review models, with the scan help line", async () => {
    fakeApi(routes());
    renderApp("/teams/2?tab=models", { unfolded: true });
    const review = await screen.findByRole("region", { name: "Review models" });
    const scan = await screen.findByRole("region", { name: "Security scan" });
    expect(review.nextElementSibling).toBe(scan);
    expect(scan).toHaveTextContent("Tried in order. If one fails or hits its limit, the next one is used. A scan uses only the first usable one.");
    expect(await within(scan).findByText("same as review models")).toBeInTheDocument();
  });

  it("shows a viewer the models and their states with no button that changes them", async () => {
    fakeApi(routes(viewer, asViewer, readOnlyChain));
    renderApp("/teams/2?tab=models", { unfolded: true });
    expect(await screen.findByRole("heading", { name: "Payments" })).toBeInTheDocument();
    const qwen = await entry("qwen3.5");
    expect(qwen).toHaveTextContent("openrouter / qwen/qwen3.5");
    expect(qwen).toHaveTextContent("Key set");
    expect(qwen).toHaveTextContent("Used in: team Payments, main/acme/payments");
    expect(qwen).not.toHaveTextContent("Base URL");
    expect(within(qwen).queryByRole("button")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /^Test/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("form", { name: "Add a model" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Add model" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Set team models" })).not.toBeInTheDocument();
    const chain = await screen.findByRole("region", { name: "Review models" });
    expect(within(await within(chain).findByRole("list", { name: "Review models" })).getAllByRole("listitem")).toHaveLength(2);
    expect(within(chain).getByText("qwen3.5")).toBeInTheDocument();
    expect(within(chain).queryByRole("button", { name: "Save" })).not.toBeInTheDocument();
    expect(within(chain).queryByRole("button", { name: "Clear" })).not.toBeInTheDocument();
  });

  it("shows No key for an entry that needs no API key, in place of the key state", async () => {
    const local = { ...teamModelQwen, id: "t-local", name: "local", key: { set: false, updatedAt: null }, noKey: true };
    fakeApi(routes(viewer, { ...asViewer, models: [local] }, readOnlyChain));
    renderApp("/teams/2?tab=models", { unfolded: true });
    const row = await entry("local");
    expect(row).toHaveTextContent("No key");
    expect(row).not.toHaveTextContent("Key not set");
  });

  it("lets a maintainer add an entry with a write-only key, and forgets the key", async () => {
    const fake = fakeApi({ ...routes(), "POST /api/teams/2/models": { status: 201, body: { ...teamModelQwen, id: "t-new", name: "Mistral" } } });
    renderApp("/teams/2?tab=models", { unfolded: true });
    await userEvent.click(await screen.findByRole("button", { name: "Add model" }));
    const form = await screen.findByRole("form", { name: "Add a model" });
    // Only an admin says which global entries teams may use.
    expect(within(form).queryByRole("switch")).not.toBeInTheDocument();
    await userEvent.type(within(form).getByLabelText("Name"), "Mistral");
    await userEvent.selectOptions(within(form).getByLabelText("Provider"), "mistral");
    await userEvent.type(within(form).getByLabelText("Model"), "mistral-large");
    const key = within(form).getByLabelText("API key");
    expect(key).toHaveAttribute("type", "password");
    expect(key).toHaveAttribute("autocomplete", "new-password");
    await userEvent.type(key, "sk-team-secret");
    await userEvent.click(within(form).getByRole("button", { name: "Add model" }));
    const [post] = fake.find("POST", "/api/teams/2/models");
    expect(post.headers.get("X-CSRF-Token")).toBe("csrf-maint");
    expect(post.body).toEqual({ name: "Mistral", provider: "mistral", model: "mistral-large", baseURL: "", apiKey: "sk-team-secret" });
    expect(await within(form).findByRole("status")).toHaveTextContent("Added Mistral.");
    await vi.waitFor(() => expect(within(form).getByLabelText("API key")).toHaveValue(""));
    expect(document.body.textContent).not.toContain("sk-team-secret");
  });

  it("sends a team entry's context window and max output, and lists them", async () => {
    const fake = fakeApi({
      ...routes(maintainer, { ...teamModelsPayments, models: [{ ...teamModelQwen, contextWindow: 128_000, maxOutput: null }] }),
      "POST /api/teams/2/models": { status: 201, body: { ...teamModelQwen, id: "t-new", name: "Mistral" } },
    });
    renderApp("/teams/2?tab=models", { unfolded: true });
    expect(await entry("qwen3.5")).toHaveTextContent("128k / –");
    await userEvent.click(await screen.findByRole("button", { name: "Add model" }));
    const form = await screen.findByRole("form", { name: "Add a model" });
    await userEvent.type(within(form).getByLabelText("Name"), "Mistral");
    await userEvent.selectOptions(within(form).getByLabelText("Provider"), "mistral");
    await userEvent.type(within(form).getByLabelText("Model"), "mistral-large");
    await userEvent.type(within(form).getByLabelText("Context window"), "128000");
    await userEvent.type(within(form).getByLabelText("Max output"), "16000");
    await userEvent.type(within(form).getByLabelText("API key"), "sk-team");
    await userEvent.click(within(form).getByRole("button", { name: "Add model" }));
    expect(fake.find("POST", "/api/teams/2/models")[0].body).toEqual({
      name: "Mistral",
      provider: "mistral",
      model: "mistral-large",
      baseURL: "",
      contextWindow: 128000,
      maxOutput: 16000,
      apiKey: "sk-team",
    });
  });

  it("changes an entry's name and base URL with a PUT to the team's route", async () => {
    const fake = fakeApi({ ...routes(), "PUT /api/teams/2/models/t-qwen": { body: teamModelQwen } });
    renderApp("/teams/2?tab=models", { unfolded: true });
    await userEvent.click(within(await entry("qwen3.5")).getByRole("button", { name: "Edit qwen3.5" }));
    const form = screen.getByRole("form", { name: "Edit qwen3.5" });
    await userEvent.clear(within(form).getByLabelText("Name"));
    await userEvent.type(within(form).getByLabelText("Name"), "qwen main");
    await userEvent.click(within(form).getByRole("button", { name: "Save" }));
    expect(fake.find("PUT", "/api/teams/2/models/t-qwen")[0].body).toEqual({ name: "qwen main", baseURL: "https://router.example.com/v1" });
  });

  it("hands the compaction line to the team's add and edit forms, and shows a stored tick", async () => {
    const off = "Jobs do not compact for now: no pergent image supports this yet.";
    fakeApi(routes(maintainer, { ...teamModelsPayments, compactionOff: off, models: [{ ...teamModelQwen, compaction: true }] }));
    renderApp("/teams/2?tab=models", { unfolded: true });
    await userEvent.click(within(await entry("qwen3.5")).getByRole("button", { name: "Edit qwen3.5" }));
    const edit = screen.getByRole("form", { name: "Edit qwen3.5" });
    expect(within(edit).getByRole("checkbox", { name: "Compact when the context is full" })).toBeChecked();
    expect(within(edit).getByText(off)).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Add model" }));
    expect(within(await screen.findByRole("form", { name: "Add a model" })).getByText(off)).toBeInTheDocument();
  });

  it.each([
    ["a maintainer", maintainer, teamModelsPayments],
    ["an admin", ssoAdmin, { ...teamModelsPayments, role: "admin" as const }],
  ])("lets %s test a team entry, with Test before Edit", async (_, me, models) => {
    const fake = fakeApi({
      ...routes(me, models),
      [`POST ${paths.apiTeamModelTest(2, "t-qwen")}`]: { body: { ok: false, status: 429, ms: 420, body: "", reason: "" } },
    });
    renderApp("/teams/2?tab=models", { unfolded: true });
    const qwen = await entry("qwen3.5");
    expect(within(qwen).getAllByRole("button").map((e) => e.getAttribute("aria-label"))).toEqual(["Test qwen3.5", "Edit qwen3.5", "Remove qwen3.5"]);
    await userEvent.click(within(qwen).getByRole("button", { name: "Test qwen3.5" }));
    expect(await within(qwen).findByRole("status")).toHaveTextContent("Key accepted, rate-limited · 429 · 0.4 s");
    // A maintainer is sent no body, so no box shows one.
    expect(qwen.querySelector("pre")).toBeNull();
    expect(fake.find("POST", paths.apiTeamModelTest(2, "t-qwen"))).toHaveLength(1);
  });

  it("tests the team's edit and add forms with the team's form route", async () => {
    const fake = fakeApi({
      ...routes(),
      [`POST ${paths.apiTeamModelsTest(2)}`]: { body: { ok: false, status: 404, ms: 290, body: "", reason: "" } },
    });
    renderApp("/teams/2?tab=models", { unfolded: true });
    await userEvent.click(within(await entry("qwen3.5")).getByRole("button", { name: "Edit qwen3.5" }));
    const form = screen.getByRole("form", { name: "Edit qwen3.5" });
    await userEvent.click(within(form).getByRole("button", { name: "Test" }));
    expect(await within(form).findByRole("status")).toHaveTextContent("Model or URL not found · 404 · 0.3 s");
    expect(fake.find("POST", paths.apiTeamModelsTest(2))[0].body).toEqual({ id: "t-qwen", baseURL: "https://router.example.com/v1" });
    await userEvent.click(within(form).getByRole("button", { name: "Cancel" }));
    await userEvent.click(screen.getByRole("button", { name: "Add model" }));
    const addForm = screen.getByRole("form", { name: "Add a model" });
    await userEvent.selectOptions(within(addForm).getByLabelText("Provider"), "mistral");
    await userEvent.type(within(addForm).getByLabelText("Model"), "small");
    await userEvent.type(within(addForm).getByLabelText("API key"), "sk-m");
    await userEvent.click(within(addForm).getByRole("button", { name: "Test" }));
    await within(addForm).findByRole("status");
    expect(fake.find("POST", paths.apiTeamModelsTest(2))[1].body).toEqual({ provider: "mistral", model: "small", baseURL: "", apiKey: "sk-m" });
  });

  it("asks before a removal, naming the models it is removed from", async () => {
    const confirm = vi.fn(() => true);
    vi.stubGlobal("confirm", confirm);
    const fake = fakeApi({ ...routes(), "DELETE /api/teams/2/models/t-qwen": { status: 204 } });
    renderApp("/teams/2?tab=models", { unfolded: true });
    await userEvent.click(within(await entry("qwen3.5")).getByRole("button", { name: "Remove qwen3.5" }));
    expect(confirm).toHaveBeenCalledWith(
      "Remove qwen3.5? Its key is deleted, and it is removed from: team Payments, main/acme/payments.",
    );
    expect(fake.find("DELETE", "/api/teams/2/models/t-qwen")[0].headers.get("X-CSRF-Token")).toBe("csrf-maint");
  });

  it("removes nothing when the confirmation is refused", async () => {
    vi.stubGlobal("confirm", vi.fn(() => false));
    const fake = fakeApi(routes());
    renderApp("/teams/2?tab=models", { unfolded: true });
    await userEvent.click(within(await entry("qwen3.5")).getByRole("button", { name: "Remove qwen3.5" }));
    expect(fake.find("DELETE", "/api/teams/2/models/t-qwen")).toHaveLength(0);
  });

  it("offers the team's models and the global models teams may use in the picker, and saves them", async () => {
    const opusForTeams = { ...entrySonnet, id: "m-opus", name: "Claude Opus", model: "claude-opus" };
    const chain: ChainView = { ...chainTeam, choices: [choice(entryTeamQwen), choice(entrySonnet), choice(opusForTeams)] };
    const fake = fakeApi({ ...routes(maintainer, teamModelsPayments, chain), "PUT /api/teams/2/chain": { body: chain } });
    renderApp("/teams/2?tab=models", { unfolded: true });
    const card = await screen.findByRole("region", { name: "Review models" });
    const pick = await within(card).findByRole("combobox", { name: "Choose a model to add" });
    expect(within(pick).getAllByRole("option").map((o) => o.textContent)).toEqual(["Choose a model to add", "Claude Opus (global)"]);
    await userEvent.selectOptions(pick, "Claude Opus (global)");
    await userEvent.click(within(card).getByRole("button", { name: "Add" }));
    await userEvent.click(within(card).getByRole("button", { name: "Move Claude Opus up" }));
    await userEvent.click(within(card).getByRole("button", { name: "Save" }));
    const [put] = fake.find("PUT", "/api/teams/2/chain");
    expect(put.headers.get("X-CSRF-Token")).toBe("csrf-maint");
    expect(put.body).toEqual({
      entries: [
        { source: "team", id: "t-qwen" },
        { source: "global", id: "m-opus" },
        { source: "global", id: "m-sonnet" },
      ],
    });
    expect(await within(card).findByRole("status")).toHaveTextContent("Saved.");
  });

  it("shows the global review models while the team has none, and Set team models starts from none", async () => {
    // The server shows the global review models the team's repositories use.
    const none: ChainView = { ...chainGlobal, scope: "team", entries: [entryConfig, entrySonnet], choices: [choice(entryTeamQwen), choice(entrySonnet)] };
    const fake = fakeApi({ ...routes(maintainer, teamModelsPayments, none), "PUT /api/teams/2/chain": { body: chainTeam } });
    renderApp("/teams/2?tab=models", { unfolded: true });
    const card = await screen.findByRole("region", { name: "Review models" });
    expect(await within(card).findByText("This team has no models of its own: its repositories use the global review models.")).toBeInTheDocument();
    expect(within(card).getByText("openai/gpt-5")).toBeInTheDocument();
    expect(within(card).queryByRole("button", { name: "Save" })).not.toBeInTheDocument();
    // No models of its own: nothing to clear.
    expect(within(card).queryByRole("button", { name: "Clear" })).not.toBeInTheDocument();
    expect(within(card).queryByRole("button", { name: "Make a team list" })).not.toBeInTheDocument();
    await userEvent.click(within(card).getByRole("button", { name: "Set team models" }));
    expect(within(card).getByText("No models yet.")).toBeInTheDocument();
    await userEvent.selectOptions(within(card).getByRole("combobox", { name: "Choose a model to add" }), "qwen3.5 (team Payments)");
    await userEvent.click(within(card).getByRole("button", { name: "Add" }));
    await userEvent.click(within(card).getByRole("button", { name: "Save" }));
    expect(fake.find("PUT", "/api/teams/2/chain")[0].body).toEqual({ entries: [{ source: "team", id: "t-qwen" }] });
  });

  it("shows a banner while a model has a mark, and clears it with the team's route", async () => {
    const until = "2026-11-21T14:00:00Z";
    const marked = { ...teamModelQwen, mark: { class: "billing" as const, until, setAt: until, live: true } };
    const fake = fakeApi({
      ...routes(maintainer, { ...teamModelsPayments, models: [marked] }),
      "DELETE /api/teams/2/models/t-qwen/mark": { status: 204 },
    });
    renderApp("/teams/2?tab=models", { unfolded: true });
    expect(await screen.findByRole("note", { name: "Marked models" })).toHaveTextContent("qwen3.5: out of credit until 2026-11-21 14:00 UTC");
    await userEvent.click(within(await entry("qwen3.5")).getByRole("button", { name: "Clear mark of qwen3.5" }));
    expect(fake.find("DELETE", "/api/teams/2/models/t-qwen/mark")[0].headers.get("X-CSRF-Token")).toBe("csrf-maint");
  });

  it("clears a team model's mark from the review models with the team's route", async () => {
    const marked = { ...entryTeamQwen, position: 1, state: "exhausted" as const, class: "quota" as const, until: "2026-11-21T14:00:00Z", canClear: true };
    const fake = fakeApi({
      ...routes(maintainer, teamModelsPayments, { ...chainTeam, entries: [marked, { ...entrySonnet, position: 2 }] }),
      "DELETE /api/teams/2/models/t-qwen/mark": { status: 204 },
    });
    renderApp("/teams/2?tab=models", { unfolded: true });
    const card = await screen.findByRole("region", { name: "Review models" });
    await userEvent.click(await within(card).findByRole("button", { name: "Clear mark of qwen3.5" }));
    expect(fake.find("DELETE", "/api/teams/2/models/t-qwen/mark")).toHaveLength(1);
  });

  it("team: Clear goes back to the global models", async () => {
    const back: ChainView = { ...chainGlobal, scope: "team", entries: [entryConfig, entrySonnet], choices: chainTeam.choices };
    const fake = fakeApi({ ...routes(), "PUT /api/teams/2/chain": { body: back } });
    const confirm = vi.spyOn(window, "confirm").mockReturnValueOnce(false).mockReturnValueOnce(true);
    renderApp("/teams/2?tab=models", { unfolded: true });
    const card = await screen.findByRole("region", { name: "Review models" });
    expect(within(card).queryByText(/Save it with no entries/)).not.toBeInTheDocument();
    await userEvent.click(await within(card).findByRole("button", { name: "Clear" }));
    expect(confirm).toHaveBeenLastCalledWith(expect.stringContaining("the global review models"));
    // Told no, nothing is sent.
    expect(fake.find("PUT", "/api/teams/2/chain")).toHaveLength(0);
    await userEvent.click(within(card).getByRole("button", { name: "Clear" }));
    confirm.mockRestore();
    const [put] = fake.find("PUT", "/api/teams/2/chain");
    expect(put.headers.get("X-CSRF-Token")).toBe("csrf-maint");
    expect(put.body).toEqual({ entries: [] });
    expect(await within(card).findByRole("status")).toHaveTextContent("Cleared.");
    expect(within(card).getByText("This team has no models of its own: its repositories use the global review models.")).toBeInTheDocument();
    expect(within(card).getByRole("button", { name: "Set team models" })).toBeInTheDocument();
  });

  it("lists are labelled by what they hold, and none says chain", async () => {
    fakeApi(routes());
    renderApp("/teams/2?tab=models", { unfolded: true });
    const card = await screen.findByRole("region", { name: "Review models" });
    expect(await within(card).findByRole("list", { name: "Review models" })).toBeInTheDocument();
    await screen.findByRole("region", { name: "Security scan" });
    const labels = [...document.querySelectorAll("[aria-label]")].map((e) => e.getAttribute("aria-label") ?? "");
    expect(labels.filter((l) => /chain/i.test(l))).toEqual([]);
    expect(screen.getByRole("main")).not.toHaveTextContent(/\bchain\b/i);
  });

  it("says No models yet when the team has no model of its own", async () => {
    fakeApi(routes(maintainer, { ...teamModelsPayments, models: [] }));
    renderApp("/teams/2?tab=models", { unfolded: true });
    const list = await screen.findByRole("region", { name: "Model list" });
    expect(await within(list).findByText("No models yet.")).toBeInTheDocument();
  });

  it("shows not found for a team the session doesn't see", async () => {
    fakeApi({ "GET /api/me": { body: viewer }, "GET /api/teams/9": { status: 404, body: { error: "not found" } } });
    renderApp("/teams/9");
    expect(await screen.findByRole("heading", { name: "Not found" })).toBeInTheDocument();
  });

  it("shows a model's name as text, never as HTML", async () => {
    fakeApi(routes(maintainer, { ...teamModelsPayments, models: [{ ...teamModelQwen, name: "<b>x</b>" }] }));
    renderApp("/teams/2?tab=models", { unfolded: true });
    expect(await entry("<b>x</b>")).toBeInTheDocument();
    expect(document.querySelector("main b b")).toBeNull();
  });
});

describe("TeamModels: no chain B", () => {
  it("has no chain B card, and asks for no panel chain", async () => {
    const fake = fakeApi(routes());
    renderApp("/teams/2?tab=models", { unfolded: true });
    const card = await screen.findByRole("region", { name: "Review models" });
    expect(await within(card).findByText("Claude Sonnet")).toBeInTheDocument();
    expect(document.body).not.toHaveTextContent(/\bchain B\b/i);
    expect(fake.calls.filter((c) => c.url.includes("panel-chain"))).toHaveLength(0);
  });
});
