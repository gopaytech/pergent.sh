import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";

import { paths, type ChainView, type ModelAdminView, type ModelsAdminView } from "../api";
import { fakeApi } from "../test/fakeApi";
import {
  chainGlobal,
  choice,
  commentFooter,
  defaults,
  entryConfig,
  entryOpus,
  entrySonnet,
  knowledgeGlobal,
  librarySkills,
  modelOpus,
  modelSonnet,
  models,
  operator,
  ruleSets,
  ssoAdmin,
  substrateOff,
  teamEmpty,
  teamPayments,
  viewer,
} from "../test/fixtures";
import { renderApp } from "../test/render";

afterEach(() => vi.unstubAllGlobals());

// folded lists the cards and model rows still folded.
const folded = () => [...document.querySelectorAll<HTMLButtonElement>("button[data-fold][aria-expanded='false']")];

// inSaveBar says whether a button sits in a save bar: the row that holds it
// is the last thing in the card's body, below every field.
const inSaveBar = (button: HTMLElement) => button.parentElement !== null && button.parentElement.nextElementSibling === null;

// unfold opens every folded card and model row, as an admin reading the whole page would.
async function unfold() {
  for (let shut = folded(); shut.length > 0; shut = folded()) {
    for (const b of shut) await userEvent.click(b);
  }
}

// openSettings renders the page with its cards open, waits for what it
// reads, and unfolds the rest (the model rows), as an admin reading the whole
// page would.
async function openSettings() {
  const r = renderApp("/admin/settings", { unfolded: true });
  await screen.findByRole("heading", { name: "Global settings", level: 1 });
  await waitFor(() => expect(screen.queryByText("Loading…")).not.toBeInTheDocument());
  await unfold();
  return r;
}

// settingsForm is the form of the repository settings' cards.
const settingsForm = () => screen.findByRole("form", { name: "Global settings form" });

// save presses Save in the save bar.
const save = () => userEvent.click(within(screen.getByRole("region", { name: "Unsaved changes" })).getByRole("button", { name: "Save" }));

// rowOf is the row ("set") that holds a field.
const rowOf = (el: HTMLElement) => el.closest(".set") as HTMLElement;

// expectChecked says a switch is on or off.
const expectChecked = (el: HTMLElement, on: boolean) => (on ? expect(el).toBeChecked() : expect(el).not.toBeChecked());

// openAddModel opens the Add a model form inside the Model list card.
async function openAddModel() {
  const card = await screen.findByRole("region", { name: "Model list" });
  await userEvent.click(within(card).getByRole("button", { name: "Add model" }));
  return within(card).getByRole("form", { name: "Add a model" });
}

// Scans are on, and how many run at the same time follows the config file.
const scansOn = { enabled: true, maxRunning: 1, maxRunningSet: false, configMaxRunning: 1 };

const routes = (me = ssoAdmin) => ({
  "GET /api/me": { body: me },
  "GET /api/admin/defaults": { body: defaults },
  "GET /api/admin/comment-footer": { body: commentFooter },
  "GET /api/admin/security-scans": { body: scansOn },
  "GET /api/admin/substrate": { body: substrateOff },
  "GET /api/skills": { body: librarySkills },
  "GET /api/rule-sets": { body: ruleSets },
  "GET /api/admin/models": { body: models },
  "GET /api/admin/chain": { body: { ...chainGlobal, entries: [entrySonnet] } },
  "GET /api/admin/security/chain": { body: { ...chainGlobal, source: "chain", entries: [entrySonnet] } },
  "GET /api/admin/knowledge": { body: { canEdit: true, sources: [], global: [] } },
});

describe("AdminSettings knowledge base", () => {
  it("has the global sources in a card after Review models", async () => {
    fakeApi({ ...routes(), "GET /api/admin/knowledge": { body: knowledgeGlobal } });
    renderApp("/admin/settings", { unfolded: true });
    const card = await screen.findByRole("region", { name: "Knowledge base" });
    expect(await within(card).findByRole("group", { name: "Team wiki" })).toBeInTheDocument();
    expect(card).toHaveTextContent("Before a review, a model reads the MR description and finds the docs it refers to in these sources. Doc text is not stored.");
    const review = await screen.findByRole("region", { name: "Review models" });
    expect(review.compareDocumentPosition(card) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });
});

describe("AdminSettings comment footer", () => {
  it("shows the default as a hint, and sends the text trimmed", async () => {
    const fake = fakeApi({
      ...routes(),
      "PUT /api/admin/comment-footer": { body: { ...commentFooter, note: "Run by the team" } },
    });
    await openSettings();
    const form = await screen.findByRole("form", { name: "Comment footer" });
    const input = within(form).getByLabelText("Text");
    expect(input).toHaveValue("");
    expect(input).toHaveAttribute("placeholder", commentFooter.default);
    await userEvent.type(input, "  Run by the team ");
    await userEvent.click(within(form).getByRole("button", { name: "Save footer" }));
    expect(await within(form).findByRole("status")).toHaveTextContent("Comment footer saved.");
    const [put] = fake.find("PUT", "/api/admin/comment-footer");
    expect(put.headers.get("X-CSRF-Token")).toBe("csrf-123");
    expect(put.body).toEqual({ note: "Run by the team" });
    expect(input).toHaveValue("Run by the team");
  });

  it("sends an empty text to go back to the default", async () => {
    const fake = fakeApi({
      ...routes(),
      "GET /api/admin/comment-footer": { body: { ...commentFooter, note: "Run by the team" } },
      "PUT /api/admin/comment-footer": { body: commentFooter },
    });
    await openSettings();
    const form = await screen.findByRole("form", { name: "Comment footer" });
    await userEvent.clear(within(form).getByLabelText("Text"));
    await userEvent.click(within(form).getByRole("button", { name: "Save footer" }));
    await within(form).findByRole("status");
    expect(fake.find("PUT", "/api/admin/comment-footer")[0].body).toEqual({ note: "" });
  });

  it("shows why the server refused the text", async () => {
    fakeApi({
      ...routes(),
      "PUT /api/admin/comment-footer": { status: 400, body: { error: "The footer text can't contain <." } },
    });
    await openSettings();
    const form = await screen.findByRole("form", { name: "Comment footer" });
    await userEvent.type(within(form).getByLabelText("Text"), "a <b>");
    await userEvent.click(within(form).getByRole("button", { name: "Save footer" }));
    expect(await within(form).findByText(/can't contain </)).toBeInTheDocument();
  });
});

describe("AdminSettings security scan", () => {
  afterEach(() => vi.restoreAllMocks());
  const scanCard = () => screen.findByRole("region", { name: "Security scan" });
  const scanSwitch = async () => within(await scanCard()).findByRole("switch", { name: "Allow scans" });

  it("admin: one Security scan card holds the switch and the models", async () => {
    fakeApi({ ...routes(), "GET /api/admin/security/chain": { body: { ...chainGlobal, source: "global", entries: [entrySonnet, entryOpus] } } });
    renderApp("/admin/settings");
    const card = await scanCard();
    const head = within(card).getByRole("button", { name: /^Security scan/ });
    // The folded card holds the switch and the models, and its title is the title alone.
    await within(card).findAllByText("Claude Opus");
    expect(head).toHaveTextContent(/^Security scan$/);
    expect(screen.queryByRole("region", { name: "Security scans" })).not.toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "Security scan models" })).not.toBeInTheDocument();
    expect(screen.queryByRole("form", { name: "Security scans" })).not.toBeInTheDocument();
    await userEvent.click(head);
    const on = await within(card).findByRole("switch", { name: "Allow scans" });
    expect(on).toBeChecked();
    expect(card).toHaveTextContent("Let maintainers and admins start security scans. Turning this off fails the queued scans; running scans finish.");
    // The switch comes first, then the models.
    const list = within(card).getByRole("list", { name: "Security scan models" });
    expect(on.compareDocumentPosition(list) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    // The switch saves on click: it has no Save of its own.
    expect(within(card).queryByRole("button", { name: "Save" })).not.toBeInTheDocument();
  });

  it("admin: turning the switch off asks, then saves", async () => {
    const fake = fakeApi({ ...routes(), "PUT /api/admin/security-scans": { body: { ...scansOn, enabled: false } } });
    const ask = vi.spyOn(window, "confirm").mockReturnValue(true);
    await openSettings();
    await userEvent.click(await scanSwitch());
    expect(ask).toHaveBeenCalledWith(expect.stringContaining("fails the queued scans"));
    await vi.waitFor(() => expect(fake.find("PUT", "/api/admin/security-scans")).toHaveLength(1));
    expect(fake.find("PUT", "/api/admin/security-scans")[0].body).toEqual({ enabled: false });
    const card = await scanCard();
    expect(await within(card).findByRole("status")).toHaveTextContent("Scans are off.");
    expect(within(card).getByRole("switch", { name: "Allow scans" })).not.toBeChecked();
    expect(within(card).getByRole("button", { name: /^Security scan/ })).toHaveTextContent(/^Security scan$/);
    ask.mockRestore();
  });

  it("admin: cancelling the confirm keeps scans on", async () => {
    const fake = fakeApi(routes());
    const ask = vi.spyOn(window, "confirm").mockReturnValue(false);
    await openSettings();
    const on = await scanSwitch();
    await userEvent.click(on);
    expect(ask).toHaveBeenCalledTimes(1);
    expect(fake.find("PUT", "/api/admin/security-scans")).toHaveLength(0);
    expect(on).toBeChecked();
    ask.mockRestore();
  });

  it("admin: turning the switch on saves with no question", async () => {
    const fake = fakeApi({
      ...routes(),
      "GET /api/admin/security-scans": { body: { ...scansOn, enabled: false } },
      "PUT /api/admin/security-scans": { body: scansOn },
    });
    const ask = vi.spyOn(window, "confirm").mockReturnValue(true);
    await openSettings();
    const off = await scanSwitch();
    expect(off).not.toBeChecked();
    await userEvent.click(off);
    await vi.waitFor(() => expect(fake.find("PUT", "/api/admin/security-scans")).toHaveLength(1));
    expect(fake.find("PUT", "/api/admin/security-scans")[0].body).toEqual({ enabled: true });
    expect(ask).not.toHaveBeenCalled();
    expect(await within(await scanCard()).findByRole("status")).toHaveTextContent("Scans are on.");
    expect(await scanSwitch()).toBeChecked();
    ask.mockRestore();
  });

  const limitPath = "/api/admin/security-scans/limit";
  const scanLimit = async () => within(await scanCard()).findByRole("combobox", { name: "Scans at the same time" });

  it("admin: a number of scans saves at once, and can follow the config file again", async () => {
    const fake = fakeApi({ ...routes(), [`PUT ${limitPath}`]: { body: { ...scansOn, maxRunning: 2, maxRunningSet: true } } });
    await openSettings();
    const select = await scanLimit();
    expect(select).toHaveValue("1");
    expect(within(select).getAllByRole("option")).toHaveLength(20);
    expect(rowOf(select)).toHaveTextContent("config file");
    await userEvent.selectOptions(select, "2");
    await vi.waitFor(() => expect(select).toHaveValue("2"));
    expect(await within(rowOf(select)).findByRole("status")).toHaveTextContent("Saved.");
    expect(rowOf(select)).toHaveTextContent("The config file says 1.");
    await userEvent.click(within(rowOf(select)).getByRole("button", { name: "Use config file value for Scans at the same time" }));
    await vi.waitFor(() => expect(fake.find("PUT", limitPath)).toHaveLength(2));
    expect(fake.find("PUT", limitPath).map((c) => c.body)).toEqual([{ maxRunning: 2 }, { maxRunning: null }]);
  });

  it("shows why the server refused the number of scans, and keeps it as it was", async () => {
    fakeApi({ ...routes(), [`PUT ${limitPath}`]: { status: 400, body: { error: "the number could not be saved" } } });
    await openSettings();
    await userEvent.selectOptions(await scanLimit(), "5");
    expect(await within(await scanCard()).findByText("the number could not be saved")).toBeInTheDocument();
    expect(await scanLimit()).toHaveValue("1");
  });

  it("shows why the server refused the switch, and keeps it as it was", async () => {
    fakeApi({ ...routes(), "PUT /api/admin/security-scans": { status: 400, body: { error: "the switch could not be saved" } } });
    const ask = vi.spyOn(window, "confirm").mockReturnValue(true);
    await openSettings();
    await userEvent.click(await scanSwitch());
    expect(await within(await scanCard()).findByText("the switch could not be saved")).toBeInTheDocument();
    expect(await scanSwitch()).toBeChecked();
    ask.mockRestore();
  });
});

describe("AdminSettings global page", () => {
  it("is called Global settings", async () => {
    fakeApi(routes());
    await openSettings();
    expect(screen.getByRole("heading", { name: "Global settings", level: 1 })).toBeInTheDocument();
    const nav = screen.getByRole("navigation", { name: "Main" });
    expect(within(nav).getByRole("link", { name: "Global settings" })).toHaveAttribute("href", "/admin/settings");
    expect(screen.queryByRole("region", { name: "Repository defaults" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Save defaults" })).not.toBeInTheDocument();
  });

  it("shows the repository cards in order", async () => {
    fakeApi(routes());
    await openSettings();
    const labels = [...document.querySelectorAll("[data-fold-card]")].map((c) => c.getAttribute("aria-label"));
    const wanted = ["Reviews", "Linked repositories", "Comment layout", "Skills", "Rule sets", "Review Job", "Comment footer", "Model list", "Review models", "Security scan", "Substrate"];
    // The listed cards come in this order; other cards may sit between or after them.
    let at = 0;
    for (const label of labels) if (label === wanted[at]) at++;
    expect(at).toBe(wanted.length);
    expect(labels[labels.length - 1]).toBe("Substrate");
    expect(labels.filter((l) => l?.startsWith("Security scan"))).toEqual(["Security scan"]);
  });

  it("says config file or custom on each row", async () => {
    const fake = fakeApi({
      ...routes(),
      "GET /api/admin/defaults": { body: { ...defaults, config: { ...defaults.config, maxTurns: 30 }, pinned: { maxTurns: true } } },
      "PUT /api/admin/defaults": { body: defaults },
    });
    await openSettings();
    const form = await settingsForm();
    const steps = rowOf(within(form).getByLabelText("Max steps"));
    expect(within(steps).getByText("custom")).toHaveClass("badge", "source");
    expect(within(steps).getByText("The config file says 30.")).toBeInTheDocument();
    const timeout = rowOf(within(form).getByLabelText("Timeout (seconds)"));
    expect(within(timeout).getByText("config file")).toHaveClass("badge", "cfg");
    expect(within(timeout).queryByRole("button", { name: /^Use config file value/ })).not.toBeInTheDocument();
    expect(within(form).getAllByRole("button", { name: /^Use config file value/ })).toHaveLength(1);
    expect(form).not.toHaveTextContent("From config");
    expect(form).not.toHaveTextContent("the config says");
    await userEvent.click(within(steps).getByRole("button", { name: "Use config file value for Max steps" }));
    expect(within(form).getByLabelText("Max steps")).toHaveValue("30");
    await save();
    expect(fake.find("PUT", "/api/admin/defaults")[0].body).toMatchObject({ maxTurns: null });
  });

  it("says config file on every row that follows the config", async () => {
    fakeApi(routes());
    await openSettings();
    const form = await settingsForm();
    const rows = [...form.querySelectorAll(".set .name")];
    expect(rows.length).toBeGreaterThan(10);
    for (const name of rows) expect(within(name as HTMLElement).getByText("config file")).toHaveClass("badge", "cfg");
    for (const card of ["Linked repositories", "Comment layout"]) {
      expect(within(screen.getByRole("region", { name: card })).getAllByRole("heading")[0]).toHaveTextContent("config file");
    }
    expect(within(form).queryByRole("button", { name: /^Use config file value/ })).not.toBeInTheDocument();
  });

  it("saves all cards from one bar", async () => {
    const fake = fakeApi({ ...routes(), "PUT /api/admin/defaults": { body: { ...defaults, approve: false, maxTurns: 90 } } });
    await openSettings();
    expect(screen.queryByRole("region", { name: "Unsaved changes" })).not.toBeInTheDocument();
    const reviews = screen.getByRole("region", { name: "Reviews" });
    await userEvent.click(within(reviews).getByRole("switch", { name: "Approve clean reviews" }));
    expect(screen.getByRole("region", { name: "Unsaved changes" })).toBeInTheDocument();
    const job = screen.getByRole("region", { name: "Review Job" });
    await userEvent.clear(within(job).getByLabelText("Max steps"));
    await userEvent.type(within(job).getByLabelText("Max steps"), "90");
    await save();
    await waitFor(() => expect(fake.find("PUT", "/api/admin/defaults")).toHaveLength(1));
    expect(fake.find("PUT", "/api/admin/defaults")[0].body).toMatchObject({ approve: false, maxTurns: 90 });
    expect(await screen.findByText("Saved.")).toBeInTheDocument();
    expect(screen.queryByRole("region", { name: "Unsaved changes" })).not.toBeInTheDocument();
  });

  it("starts the form again after a save whose answer is what was saved before", async () => {
    // The server answers with the same view the page read: nothing in it changed.
    const fake = fakeApi({ ...routes(), "PUT /api/admin/defaults": { body: defaults } });
    await openSettings();
    const approve = () => screen.getByRole("switch", { name: "Approve clean reviews" });
    await userEvent.click(approve());
    expect(approve()).not.toBeChecked();
    await save();
    await waitFor(() => expect(fake.find("PUT", "/api/admin/defaults")).toHaveLength(1));
    expect(await screen.findByText("Saved.")).toBeInTheDocument();
    // The draft is the answer again: clean, no bar, and the guard lets the page go.
    expect(approve()).toBeChecked();
    expect(screen.queryByRole("region", { name: "Unsaved changes" })).not.toBeInTheDocument();
    await userEvent.click(approve());
    expect(screen.getByRole("region", { name: "Unsaved changes" })).toBeInTheDocument();
  });

  it("takes the person to the form's own field, not another with the same label", async () => {
    fakeApi(routes());
    await openSettings();
    // Another card of the page may name a field the same way.
    const other = document.createElement("input");
    other.setAttribute("aria-label", "Max steps");
    document.body.prepend(other);
    try {
      const form = await settingsForm();
      const steps = within(form).getByLabelText("Max steps");
      await userEvent.clear(steps);
      await userEvent.type(steps, "999");
      await save();
      expect(steps).toHaveFocus();
      expect(other).not.toHaveFocus();
    } finally {
      other.remove();
    }
  });

  it("shows a built-in re-run cap empty, so it does not block a save", async () => {
    const builtIn = {
      ...defaults,
      rerunLimitPerMR: 0,
      rerunLimitPerRepo: 0,
      config: { ...defaults.config, rerunLimitPerMR: 0, rerunLimitPerRepo: 0 },
    };
    const fake = fakeApi({ ...routes(), "GET /api/admin/defaults": { body: builtIn }, "PUT /api/admin/defaults": { body: builtIn } });
    await openSettings();
    const form = await settingsForm();
    expect(within(form).getByLabelText("Re-run cap per MR/PR (per day)")).toHaveValue(null);
    expect(within(form).getByLabelText("Re-run cap per repository (per day)")).toHaveValue(null);
    await userEvent.click(within(form).getByRole("switch", { name: "Approve clean reviews" }));
    await save();
    await waitFor(() => expect(fake.find("PUT", "/api/admin/defaults")).toHaveLength(1));
    expect(fake.find("PUT", "/api/admin/defaults")[0].body).toMatchObject({ approve: false, rerunLimitPerMR: null, rerunLimitPerRepo: null });
  });

  it("opens a folded card to show a problem", async () => {
    const fake = fakeApi(routes());
    renderApp("/admin/settings");
    await screen.findByRole("heading", { name: "Global settings", level: 1 });
    const job = await screen.findByRole("region", { name: "Review Job" });
    const fold = within(job).getAllByRole("button")[0];
    expect(fold).toHaveAttribute("aria-expanded", "false");
    await userEvent.click(fold);
    const timeout = within(job).getByLabelText("Timeout (seconds)");
    await userEvent.clear(timeout);
    await userEvent.type(timeout, "5");
    await userEvent.click(fold);
    expect(fold).toHaveAttribute("aria-expanded", "false");
    await save();
    expect(fold).toHaveAttribute("aria-expanded", "true");
    expect(within(screen.getByRole("region", { name: "Unsaved changes" })).getByRole("alert")).toHaveTextContent(
      "The timeout is a whole number of seconds, from 60 to 7200.",
    );
    expect(fake.find("PUT", "/api/admin/defaults")).toHaveLength(0);
  });

  it("discards every card", async () => {
    fakeApi(routes());
    await openSettings();
    const reviews = screen.getByRole("region", { name: "Reviews" });
    const skills = screen.getByRole("region", { name: "Skills" });
    await userEvent.click(within(reviews).getByRole("switch", { name: "Quiet reviews" }));
    await userEvent.click(within(skills).getByRole("switch", { name: "Skill security-review" }));
    // Fold Skills: Discard puts back a folded card too.
    await userEvent.click(within(skills).getAllByRole("button")[0]);
    const bar = screen.getByRole("region", { name: "Unsaved changes" });
    expect(bar).toHaveTextContent("You have unsaved changes to the settings above.");
    await userEvent.click(within(bar).getByRole("button", { name: "Discard" }));
    expect(within(reviews).getByRole("switch", { name: "Quiet reviews" })).not.toBeChecked();
    await userEvent.click(within(skills).getAllByRole("button")[0]);
    expect(within(skills).getByRole("switch", { name: "Skill security-review" })).not.toBeChecked();
    expect(within(skills).getByRole("switch", { name: "Skill code-review" })).toBeChecked();
    expect(screen.queryByRole("region", { name: "Unsaved changes" })).not.toBeInTheDocument();
  });

  it("asks before leaving with unsaved changes", async () => {
    fakeApi({ ...routes(), "GET /api/users": { body: [] } });
    const ask = vi.spyOn(window, "confirm").mockReturnValueOnce(false);
    await openSettings();
    await userEvent.click(screen.getByRole("switch", { name: "Approve clean reviews" }));
    await userEvent.click(within(screen.getByRole("navigation", { name: "Main" })).getByRole("link", { name: /^Users/ }));
    expect(ask).toHaveBeenCalledWith("You have unsaved changes. Leave and lose them?");
    expect(screen.getByTestId("location")).toHaveTextContent("/admin/settings");
    expect(screen.getByRole("switch", { name: "Approve clean reviews" })).not.toBeChecked();
    ask.mockRestore();
  });
});

describe("AdminSettings repository settings", () => {
  it("sets the blocking status, and says failure status is not used while it is neutral", async () => {
    const fake = fakeApi({ ...routes(), "PUT /api/admin/defaults": { body: { ...defaults, blockingStatus: "neutral" } } });
    await openSettings();
    const form = await settingsForm();
    const blocking = within(form).getByLabelText("Status when a review finds blocking issues");
    expect(blocking).toHaveValue("failed");
    expect(within(form).queryByText("Not used: the blocking status is neutral")).not.toBeInTheDocument();
    await userEvent.selectOptions(blocking, "neutral");
    expect(within(form).getByText("Not used: the blocking status is neutral")).toBeInTheDocument();
    // The failure status stays changeable, so it can be set before going back to failed.
    expect(within(form).getByLabelText("Status when a review can't run")).toBeEnabled();
    await save();
    expect(fake.find("PUT", "/api/admin/defaults")[0].body).toMatchObject({ blockingStatus: "neutral", failureStatus: null });
  });

  it("puts a saved blocking status back on the config file value", async () => {
    const saved = { ...defaults, blockingStatus: "neutral", pinned: { blockingStatus: true } };
    const fake = fakeApi({ ...routes(), "GET /api/admin/defaults": { body: saved }, "PUT /api/admin/defaults": { body: defaults } });
    await openSettings();
    const form = await settingsForm();
    expect(within(form).getByText("Not used: the blocking status is neutral")).toBeInTheDocument();
    await userEvent.click(within(form).getByRole("button", { name: "Use config file value for Status when a review finds blocking issues" }));
    expect(within(form).getByLabelText("Status when a review finds blocking issues")).toHaveValue("failed");
    await save();
    expect(fake.find("PUT", "/api/admin/defaults")[0].body).toMatchObject({ blockingStatus: null });
  });

  it("shows the settings in a form an admin can change", async () => {
    fakeApi(routes());
    await openSettings();
    const form = await settingsForm();
    expect(within(form).getByRole("switch", { name: "Approve clean reviews" })).toBeChecked();
    expect(within(form).getByRole("switch", { name: "Review drafts" })).toBeChecked();
    expect(within(form).getByLabelText("Status when a review can't run")).toHaveValue("failed");
    expect(within(form).getByLabelText("Timeout (seconds)")).toHaveValue("600");
    expect(within(form).getByLabelText("Max steps")).toHaveValue("40");
    expect(
      within(form).getByText("Steps each review run may take before pergent stops it; each step can call several tools."),
    ).toBeInTheDocument();
    expect(within(form).getByLabelText("Memory limit")).toHaveValue("");
    expect(within(form).getByLabelText("Re-run cap per MR/PR (per day)")).toHaveValue(10);
    expect(within(form).getByLabelText("Re-run cap per repository (per day)")).toHaveValue(50);
  });

  it("names the rows as the repository page does, with the config file as the empty value", async () => {
    fakeApi(routes());
    await openSettings();
    const form = await settingsForm();
    expect(rowOf(within(form).getByLabelText("Timeout (seconds)")).querySelector(".name")).toHaveTextContent(/^Timeout \(seconds\)/);
    for (const field of ["Memory limit", "Re-run cap per MR/PR (per day)", "Re-run cap per repository (per day)"]) {
      expect(rowOf(within(form).getByLabelText(field))).toHaveTextContent(/Empty: the config file value\./);
    }
    expect(form).not.toHaveTextContent(/the global value/);
  });

  it("sends every value with a PUT, with the CSRF token", async () => {
    const fake = fakeApi({
      ...routes(),
      "PUT /api/admin/defaults": { body: { ...defaults, approve: false, jobTimeoutSeconds: 900, jobMemory: "6Gi" } },
    });
    await openSettings();
    const form = await settingsForm();
    await userEvent.click(within(form).getByRole("switch", { name: "Approve clean reviews" }));
    await userEvent.clear(within(form).getByLabelText("Timeout (seconds)"));
    await userEvent.type(within(form).getByLabelText("Timeout (seconds)"), "900");
    await userEvent.type(within(form).getByLabelText("Memory limit"), "6Gi");
    await save();
    const [put] = fake.find("PUT", "/api/admin/defaults");
    expect(put.headers.get("X-CSRF-Token")).toBe("csrf-123");
    expect(put.body).toEqual({
      approve: false,
      // Untouched, so equal to the config: null keeps them following it.
      reviewDrafts: null,
      inlineFindings: null,
      commandsAuthorAndMaintainersOnly: null,
      incrementalReviews: null,
      learnFromDismissals: null,
      quietReviews: null,
      linkedReposEnabled: null,
      commentLayout: null,
      failureStatus: null,
      blockingStatus: null,
      jobTimeoutSeconds: 900,
      maxTurns: null,
      jobMemory: "6Gi",
      rerunLimitPerMR: null,
      rerunLimitPerRepo: null,
      // Untouched too: the global skills are sent as they are.
      skills: ["code-review"],
      ruleSets: [],
    });
    const saved = await within(form).findByText("Saved.");
    expect(saved).not.toHaveClass("problem");
  });

  it("puts the Reviews rows in the repository page's order", async () => {
    fakeApi(routes());
    await openSettings();
    const reviews = screen.getByRole("region", { name: "Reviews" });
    expect([...reviews.querySelectorAll(".set .name")].map((n) => n.firstChild?.textContent?.trim())).toEqual([
      "Approve clean reviews",
      "Status when a review finds blocking issues",
      "Status when a review can't run",
      "Review drafts",
      "Inline findings",
      "Only the author and maintainers use commands",
      "Incremental reviews",
      "Learn from dismissals",
      "Quiet reviews",
    ]);
  });

  it.each([
    ["Inline findings", "inlineFindings", "Post each finding as a comment on its lines, with a one-click fix when it is small. Off keeps every finding in the review comment."],
    [
      "Only the author and maintainers use commands",
      "commandsAuthorAndMaintainersOnly",
      "When on, only the author of a change and the repository's maintainers and owners can use pergent commands on it. When off, anyone with write access can.",
    ],
    ["Incremental reviews", "incrementalReviews", "After a push, review only the files changed since the last review."],
    ["Learn from dismissals", "learnFromDismissals", "Later reviews are told what people with write access rejected, and why."],
    ["Quiet reviews", "quietReviews", "Fewer nitpicks, no suggestion threads and a shorter comment. Blocking findings, failures and approval stay the same."],
  ] as const)("shows %s with its help, and sends a change with the other values", async (name, key, help) => {
    const was = defaults[key];
    const fake = fakeApi({ ...routes(), "PUT /api/admin/defaults": { body: { ...defaults, [key]: !was, pinned: { [key]: true } } } });
    await openSettings();
    const form = await settingsForm();
    expect(within(form).getByText(help)).toBeInTheDocument();
    const toggle = within(form).getByRole("switch", { name });
    expectChecked(toggle, was);
    await userEvent.click(toggle);
    await save();
    expect(fake.find("PUT", "/api/admin/defaults")[0].body).toMatchObject({ [key]: !was, approve: null });
    expect(await within(form).findByText("Saved.")).toBeInTheDocument();
    const after = within(form).getByRole("switch", { name });
    expectChecked(after, !was);
    expect(within(rowOf(after)).getByText("custom")).toHaveClass("badge");
  });

  it("shows the linked repositories switch, off, and sends only the on/off value", async () => {
    const fake = fakeApi({
      ...routes(),
      "PUT /api/admin/defaults": { body: { ...defaults, linkedReposEnabled: true, pinned: { linkedReposEnabled: true } } },
    });
    await openSettings();
    const card = screen.getByRole("region", { name: "Linked repositories" });
    const toggle = within(card).getByRole("switch", { name: "Linked repositories" });
    // The links are not a global value.
    expect(card).toHaveTextContent("set on each repository's page");
    expect(within(card).queryByRole("textbox")).not.toBeInTheDocument();
    expect(toggle).not.toBeChecked();
    await userEvent.click(toggle);
    await save();
    const body = fake.find("PUT", "/api/admin/defaults")[0].body as Record<string, unknown>;
    expect(body).toMatchObject({ linkedReposEnabled: true });
    expect(body).not.toHaveProperty("linkedRepos");
    expect(await screen.findByText("Saved.")).toBeInTheDocument();
    const after = screen.getByRole("region", { name: "Linked repositories" });
    expect(within(after).getByRole("switch", { name: "Linked repositories" })).toBeChecked();
    expect(within(after).getAllByRole("heading")[0]).toHaveTextContent("custom");
    expect(after).toHaveTextContent("The config file says off.");
  });

  it("sends a changed comment layout with the other values", async () => {
    const fake = fakeApi({ ...routes(), "PUT /api/admin/defaults": { body: defaults } });
    await openSettings();
    const card = screen.getByRole("region", { name: "Comment layout" });
    const names = within(card).getAllByRole("listitem").map((r) => within(r).getByRole("combobox").getAttribute("aria-label"));
    expect(names).toEqual(["Summary state", "Findings state", "Dismissed state", "Checks state", "Files state"]);
    await userEvent.click(within(card).getByRole("button", { name: "Move Files up" }));
    await userEvent.click(within(card).getByRole("checkbox", { name: "Show Dismissed" }));
    await save();
    expect(fake.find("PUT", "/api/admin/defaults")[0].body).toMatchObject({
      commentLayout: ["summary:open", "findings:collapsed", "files:collapsed", "checks:open"],
    });
  });

  it("counts a layout moved back to the built-in one as no change, and sends null for it", async () => {
    const fake = fakeApi({ ...routes(), "PUT /api/admin/defaults": { body: defaults } });
    await openSettings();
    const card = screen.getByRole("region", { name: "Comment layout" });
    await userEvent.click(within(card).getByRole("button", { name: "Move Files up" }));
    expect(screen.getByRole("region", { name: "Unsaved changes" })).toBeInTheDocument();
    await userEvent.click(within(card).getByRole("button", { name: "Move Files down" }));
    expect(screen.queryByRole("region", { name: "Unsaved changes" })).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole("switch", { name: "Approve clean reviews" }));
    await save();
    expect(fake.find("PUT", "/api/admin/defaults")[0].body).toMatchObject({ commentLayout: null });
  });

  it("shows a saved layout as custom, and sends null for Use the built-in layout", async () => {
    const fake = fakeApi({
      ...routes(),
      "GET /api/admin/defaults": {
        body: { ...defaults, commentLayout: ["findings:open"], pinned: { commentLayout: true } },
      },
      "PUT /api/admin/defaults": { body: defaults },
    });
    await openSettings();
    const card = screen.getByRole("region", { name: "Comment layout" });
    expect(within(card).getAllByRole("heading")[0]).toHaveTextContent("custom");
    // The config file has no layout, so the card shows no config file value.
    expect(card).not.toHaveTextContent("The config file says");
    expect(within(card).queryByRole("button", { name: /^Use config file value/ })).not.toBeInTheDocument();
    expect(within(card).getAllByRole("listitem").map((r) => within(r).getByRole("combobox").getAttribute("aria-label"))).toEqual([
      "Findings state",
      "Summary state",
      "Dismissed state",
      "Checks state",
      "Files state",
    ]);
    await userEvent.click(within(card).getByRole("button", { name: "Use the built-in layout" }));
    await save();
    expect(fake.find("PUT", "/api/admin/defaults")[0].body).toMatchObject({ commentLayout: null });
  });

  it("saves changed re-run caps", async () => {
    const fake = fakeApi({
      ...routes(),
      "PUT /api/admin/defaults": { body: { ...defaults, rerunLimitPerMR: 3, rerunLimitPerRepo: 120 } },
    });
    await openSettings();
    const form = await settingsForm();
    const perMR = within(form).getByLabelText("Re-run cap per MR/PR (per day)");
    const perRepo = within(form).getByLabelText("Re-run cap per repository (per day)");
    await userEvent.clear(perMR);
    await userEvent.type(perMR, "3");
    await userEvent.clear(perRepo);
    await userEvent.type(perRepo, "120");
    await save();
    expect(fake.find("PUT", "/api/admin/defaults")[0].body).toMatchObject({ rerunLimitPerMR: 3, rerunLimitPerRepo: 120 });
    expect(await within(form).findByText("Saved.")).toBeInTheDocument();
    // The saved answer is what the form shows.
    expect(within(form).getByLabelText("Re-run cap per MR/PR (per day)")).toHaveValue(3);
    expect(within(form).getByLabelText("Re-run cap per repository (per day)")).toHaveValue(120);
  });

  it("sets the global rule sets in order, with no Built-in rules", async () => {
    const fake = fakeApi({ ...routes(), "PUT /api/admin/defaults": { body: defaults } });
    await openSettings();
    const form = await settingsForm();
    // Built-in rules are chosen per repository: there is no global value to set.
    expect(within(form).queryByRole("switch", { name: "Built-in rules" })).not.toBeInTheDocument();
    expect(within(form).queryByText("Built-in rules")).not.toBeInTheDocument();
    const card = screen.getByRole("region", { name: "Rule sets" });
    await userEvent.selectOptions(await within(card).findByRole("combobox", { name: "Add a rule set" }), "go-api");
    await save();
    const body = fake.find("PUT", "/api/admin/defaults")[0].body as Record<string, unknown>;
    expect(body).toMatchObject({ ruleSets: ["go-api"] });
    expect(body).not.toHaveProperty("builtInRules");
  });

  const pinnedTimeout = {
    ...defaults,
    jobTimeoutSeconds: 600,
    config: { ...defaults.config, jobTimeoutSeconds: 1800 },
    pinned: { jobTimeoutSeconds: true },
  };

  it("shows a pinned value against the config file's, and Use config file value sends null for it", async () => {
    const fake = fakeApi({
      ...routes(),
      "GET /api/admin/defaults": { body: pinnedTimeout },
      "PUT /api/admin/defaults": { body: defaults },
    });
    await openSettings();
    const form = await settingsForm();
    const row = rowOf(within(form).getByLabelText("Timeout (seconds)"));
    expect(within(row).getByText("The config file says 1800.")).toBeInTheDocument();
    expect(within(row).getByText("custom")).toHaveClass("badge");
    expect(within(form).getAllByRole("button", { name: /^Use config file value/ })).toHaveLength(1);
    expect(within(form).getByLabelText("Timeout (seconds)")).toHaveValue("600");
    await userEvent.click(within(row).getByRole("button", { name: "Use config file value for Timeout (seconds)" }));
    expect(within(form).getByLabelText("Timeout (seconds)")).toHaveValue("1800");
    await save();
    expect(fake.find("PUT", "/api/admin/defaults")[0].body).toMatchObject({ jobTimeoutSeconds: null });
  });

  it.each([
    ["Only the author and maintainers use commands", "commandsAuthorAndMaintainersOnly", "on"],
    ["Incremental reviews", "incrementalReviews", "on"],
    ["Learn from dismissals", "learnFromDismissals", "on"],
    ["Quiet reviews", "quietReviews", "off"],
  ] as const)("shows a pinned %s switch against the config file, and Use config file value sends null for it", async (name, key, says) => {
    const fake = fakeApi({
      ...routes(),
      "GET /api/admin/defaults": { body: { ...defaults, [key]: !defaults[key], pinned: { [key]: true } } },
      "PUT /api/admin/defaults": { body: defaults },
    });
    await openSettings();
    const form = await settingsForm();
    const row = rowOf(within(form).getByRole("switch", { name }));
    expect(within(row).getByText(`The config file says ${says}.`)).toBeInTheDocument();
    expectChecked(within(row).getByRole("switch", { name }), !defaults[key]);
    await userEvent.click(within(row).getByRole("button", { name: `Use config file value for ${name}` }));
    expectChecked(within(row).getByRole("switch", { name }), defaults[key]);
    await save();
    expect(fake.find("PUT", "/api/admin/defaults")[0].body).toMatchObject({ [key]: null });
  });

  it("keeps a pinned value that differs from the config when saving", async () => {
    const fake = fakeApi({
      ...routes(),
      "GET /api/admin/defaults": { body: pinnedTimeout },
      "PUT /api/admin/defaults": { body: pinnedTimeout },
    });
    await openSettings();
    const form = await settingsForm();
    await userEvent.click(within(form).getByRole("switch", { name: "Approve clean reviews" }));
    await save();
    expect(fake.find("PUT", "/api/admin/defaults")[0].body).toMatchObject({ jobTimeoutSeconds: 600, maxTurns: null });
  });

  it("lets a config timeout outside 60-7200 be saved untouched or typed, as null", async () => {
    const long = { ...defaults, jobTimeoutSeconds: 10800, config: { ...defaults.config, jobTimeoutSeconds: 10800 } };
    const fake = fakeApi({ ...routes(), "GET /api/admin/defaults": { body: long }, "PUT /api/admin/defaults": { body: long } });
    await openSettings();
    const form = await settingsForm();
    await userEvent.click(within(form).getByRole("switch", { name: "Approve clean reviews" }));
    await save();
    await waitFor(() => expect(fake.find("PUT", "/api/admin/defaults")).toHaveLength(1));
    expect(fake.find("PUT", "/api/admin/defaults")[0].body).toMatchObject({ jobTimeoutSeconds: null });
    await userEvent.clear(within(form).getByLabelText("Timeout (seconds)"));
    await userEvent.type(within(form).getByLabelText("Timeout (seconds)"), "10800");
    await userEvent.click(within(form).getByRole("switch", { name: "Approve clean reviews" }));
    await save();
    await waitFor(() => expect(fake.find("PUT", "/api/admin/defaults")).toHaveLength(2));
    expect(fake.find("PUT", "/api/admin/defaults")[1].body).toMatchObject({ jobTimeoutSeconds: null });
  });

  it("sends a changed value as it is", async () => {
    const fake = fakeApi({ ...routes(), "PUT /api/admin/defaults": { body: { ...defaults, jobTimeoutSeconds: 900 } } });
    await openSettings();
    const form = await settingsForm();
    await userEvent.clear(within(form).getByLabelText("Timeout (seconds)"));
    await userEvent.type(within(form).getByLabelText("Timeout (seconds)"), "900");
    await save();
    expect(fake.find("PUT", "/api/admin/defaults")[0].body).toMatchObject({ jobTimeoutSeconds: 900, maxTurns: null });
  });

  it("sends an emptied re-run cap as null, the config file value", async () => {
    const fake = fakeApi({ ...routes(), "PUT /api/admin/defaults": { body: defaults } });
    await openSettings();
    const form = await settingsForm();
    await userEvent.clear(within(form).getByLabelText("Re-run cap per repository (per day)"));
    await save();
    expect(fake.find("PUT", "/api/admin/defaults")[0].body).toMatchObject({ rerunLimitPerMR: null, rerunLimitPerRepo: null });
  });

  it.each(["0", "1001", "1.5"])("refuses the re-run cap %s without asking the server", async (value) => {
    const fake = fakeApi(routes());
    await openSettings();
    const form = await settingsForm();
    const perMR = within(form).getByLabelText("Re-run cap per MR/PR (per day)");
    await userEvent.clear(perMR);
    await userEvent.type(perMR, value);
    await save();
    expect(within(form).getByText("The re-run caps are whole numbers from 1 to 1000.")).toBeInTheDocument();
    expect(fake.calls.filter((c) => c.method === "PUT")).toHaveLength(0);
  });

  it("sends an emptied memory limit as null, the config file value", async () => {
    const pinnedMemory = { ...defaults, jobMemory: "6Gi", pinned: { jobMemory: true } };
    const fake = fakeApi({ ...routes(), "GET /api/admin/defaults": { body: pinnedMemory }, "PUT /api/admin/defaults": { body: defaults } });
    await openSettings();
    const form = await settingsForm();
    expect(within(rowOf(within(form).getByLabelText("Memory limit"))).getByText("The config file says none.")).toBeInTheDocument();
    await userEvent.clear(within(form).getByLabelText("Memory limit"));
    await save();
    expect(fake.find("PUT", "/api/admin/defaults")[0].body).toMatchObject({ jobMemory: null });
  });

  it.each(["abc", "59", "7201", ""])("refuses a timeout of %j without asking the server", async (text) => {
    const fake = fakeApi(routes());
    await openSettings();
    const form = await settingsForm();
    await userEvent.clear(within(form).getByLabelText("Timeout (seconds)"));
    if (text !== "") await userEvent.type(within(form).getByLabelText("Timeout (seconds)"), text);
    await save();
    expect(within(form).getByText("The timeout is a whole number of seconds, from 60 to 7200.")).toBeInTheDocument();
    expect(within(form).getByLabelText("Timeout (seconds)")).toHaveFocus();
    expect(fake.calls.filter((c) => c.method === "PUT")).toHaveLength(0);
  });

  it("sends a changed Max steps with the other values", async () => {
    const fake = fakeApi({ ...routes(), "PUT /api/admin/defaults": { body: { ...defaults, maxTurns: 90 } } });
    await openSettings();
    const form = await settingsForm();
    await userEvent.clear(within(form).getByLabelText("Max steps"));
    await userEvent.type(within(form).getByLabelText("Max steps"), "90");
    await save();
    expect(fake.find("PUT", "/api/admin/defaults")[0].body).toMatchObject({ maxTurns: 90, jobTimeoutSeconds: null });
  });

  it.each(["4", "201", ""])("refuses Max steps %j without asking the server", async (text) => {
    const fake = fakeApi(routes());
    await openSettings();
    const form = await settingsForm();
    await userEvent.clear(within(form).getByLabelText("Max steps"));
    if (text !== "") await userEvent.type(within(form).getByLabelText("Max steps"), text);
    await save();
    expect(within(form).getByText("Max steps is a whole number from 5 to 200.")).toBeInTheDocument();
    expect(fake.calls.filter((c) => c.method === "PUT")).toHaveLength(0);
  });

  it("shows the server's text when the save is refused", async () => {
    fakeApi({
      ...routes(),
      "PUT /api/admin/defaults": { status: 400, body: { error: "jobMemory must be between 256Mi and 32Gi" } },
    });
    await openSettings();
    const form = await settingsForm();
    await userEvent.type(within(form).getByLabelText("Memory limit"), "1Mi");
    await save();
    expect(await screen.findByRole("alert")).toHaveTextContent("jobMemory must be between 256Mi and 32Gi");
  });
});

describe("AdminSettings global skills", () => {
  it("shows a running total against 900 KiB, and sends the ticked skills", async () => {
    const fake = fakeApi({
      ...routes(),
      "PUT /api/admin/defaults": { body: { ...defaults, skills: ["code-review", "security-review"] } },
    });
    await openSettings();
    const picker = await screen.findByRole("group", { name: "Global skills" });
    expect(within(picker).getByRole("switch", { name: "Skill code-review" })).toBeChecked();
    expect(within(picker).getByRole("switch", { name: "Skill security-review" })).not.toBeChecked();
    expect(within(picker).getByText("Total 52 B of 900 KiB")).toBeInTheDocument();

    await userEvent.click(within(picker).getByRole("switch", { name: "Skill security-review" }));
    expect(within(picker).getByText("Total 113 B of 900 KiB")).toBeInTheDocument();
    await save();
    expect(fake.find("PUT", "/api/admin/defaults")[0].body).toMatchObject({ skills: ["code-review", "security-review"] });
    expect(await screen.findByText("Saved.")).toBeInTheDocument();
  });

  it("refetches the library after a save, so global marks and warnings aren't stale", async () => {
    let skillReads = 0;
    const fake = fakeApi({
      ...routes(),
      "GET /api/skills": () => ({ body: skillReads++ === 0 ? librarySkills : librarySkills.map((s) => ({ ...s, inDefaults: true })) }),
      "PUT /api/admin/defaults": { body: { ...defaults, skills: ["code-review", "security-review"] } },
    });
    await openSettings();
    const picker = await screen.findByRole("group", { name: "Global skills" });
    await userEvent.click(within(picker).getByRole("switch", { name: "Skill security-review" }));
    await save();
    expect(await screen.findByText("Saved.")).toBeInTheDocument();
    await waitFor(() => expect(fake.find("GET", "/api/skills")).toHaveLength(2));
  });

  it("shows a stored skill the library no longer has, and drops it on save", async () => {
    const fake = fakeApi({
      ...routes(),
      "GET /api/admin/defaults": { body: { ...defaults, skills: ["code-review", "old-skill"] } },
      "PUT /api/admin/defaults": { body: { ...defaults, skills: ["code-review"] } },
    });
    await openSettings();
    const picker = await screen.findByRole("group", { name: "Global skills" });
    const old = within(picker).getByRole("switch", { name: "Skill old-skill" });
    expect(old).toBeChecked();
    expect(old.closest(".skill")).toHaveTextContent("not in the library");
    expect(picker).toHaveTextContent("old-skill is no longer in the library");
    expect(picker).toHaveTextContent("Saving removes it from the global skills.");
    // It counts for nothing in the total.
    expect(within(picker).getByText("Total 52 B of 900 KiB")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("switch", { name: "Approve clean reviews" }));
    await save();
    expect(fake.find("PUT", "/api/admin/defaults")[0].body).toMatchObject({ skills: ["code-review"] });
  });

  it("flags a total over 900 KiB and shows the server's 400 message", async () => {
    const big = [
      { ...librarySkills[0], size: 600 * 1024 },
      { ...librarySkills[1], size: 400 * 1024, inDefaults: true },
    ];
    fakeApi({
      ...routes(),
      "GET /api/skills": { body: big },
      "GET /api/admin/defaults": { body: { ...defaults, skills: ["code-review", "security-review"] } },
      "PUT /api/admin/defaults": {
        status: 400,
        body: { error: "the library skills come to 1000 KiB; a review takes at most 900 KiB" },
      },
    });
    await openSettings();
    const picker = await screen.findByRole("group", { name: "Global skills" });
    const total = within(picker).getByText("Total 1000 KiB of 900 KiB");
    expect(total).toHaveClass("problem");
    await userEvent.click(screen.getByRole("switch", { name: "Approve clean reviews" }));
    await save();
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "the library skills come to 1000 KiB; a review takes at most 900 KiB",
    );
  });

  it("can save an empty list, and says what that means", async () => {
    const fake = fakeApi({ ...routes(), "PUT /api/admin/defaults": { body: { ...defaults, skills: [] } } });
    await openSettings();
    const picker = await screen.findByRole("group", { name: "Global skills" });
    await userEvent.click(within(picker).getByRole("switch", { name: "Skill code-review" }));
    expect(within(picker).getByText(/gets no skills/)).toBeInTheDocument();
    await save();
    expect(fake.find("PUT", "/api/admin/defaults")[0].body).toMatchObject({ skills: [] });
  });

  it("leaves the skills out of the save when the library can't be read", async () => {
    const fake = fakeApi({
      ...routes(),
      "GET /api/skills": { status: 500, body: { error: "boom" } },
      "PUT /api/admin/defaults": { body: defaults },
    });
    await openSettings();
    const form = await settingsForm();
    expect(await within(form).findByText("boom")).toBeInTheDocument();
    await userEvent.click(within(form).getByRole("switch", { name: "Approve clean reviews" }));
    await save();
    // Left out, the API keeps the stored list.
    expect(fake.find("PUT", "/api/admin/defaults")[0].body).not.toHaveProperty("skills");
  });
});

describe("AdminSettings models", () => {
  const listed = (over: Partial<ModelsAdminView> = {}) => ({ ...routes(operator), "GET /api/admin/models": { body: { ...models, ...over } } });
  const entry = (name: string) => screen.findByRole("group", { name });

  it("lists each model by its name, with its provider and model, default mark, base URL, key and chains", async () => {
    fakeApi(listed());
    await openSettings();
    const sonnet = await entry("Claude Sonnet");
    expect(sonnet).toHaveTextContent("anthropic / claude-sonnet");
    expect(within(sonnet).getByText("default")).toBeInTheDocument();
    expect(sonnet).toHaveTextContent("set · changed 3 days ago");
    // The repositories that name no model follow the default.
    expect(sonnet).toHaveTextContent("3 repositories name no model and follow it");
    // The chains that name an entry are left to the removal's confirmation.
    expect(sonnet).not.toHaveTextContent("In chains");
    const opus = await entry("Claude Opus");
    expect(within(opus).queryByText("default")).not.toBeInTheDocument();
    expect(opus).toHaveTextContent("https://llm.example.com/v1");
    // No key is ever in the page, nor an input for one until Replace.
    expect(within(opus).queryByLabelText("New API key")).not.toBeInTheDocument();
    // The only text input is the model limit: none for a key.
    expect(within(opus).getAllByRole("textbox").map((e) => e.getAttribute("aria-label"))).toEqual(["Model limit of Claude Opus"]);
  });

  it("shows each entry's tokens this month against its model limit, amber from 80% and red when used up", async () => {
    fakeApi(
      listed({
        models: [
          { ...modelSonnet, used: 1234 },
          { ...modelOpus, limit: 5000, used: 4200 },
          { ...modelOpus, id: "m-full", name: "Full", limit: 100, used: 100 },
        ],
      }),
    );
    await openSettings();
    const sonnet = await entry("Claude Sonnet");
    expect(sonnet).toHaveTextContent("Tokens this month: 1,234");
    expect(sonnet).toHaveTextContent("Tokens per calendar month (UTC): input, cache read, cache write, output and reasoning. On every instance and repository. Empty: no limit.");
    expect(sonnet).not.toHaveTextContent("input plus output");
    expect(within(sonnet).queryByRole("meter")).not.toBeInTheDocument();
    expect(within(sonnet).getByLabelText("Model limit of Claude Sonnet")).toHaveValue("");
    const opus = await entry("Claude Opus");
    expect(opus).toHaveTextContent("Tokens this month: 4,200 of 5,000");
    expect(within(opus).getByRole("meter", { name: "Tokens of Claude Opus this month" })).toHaveClass("warn");
    expect(within(opus).getByLabelText("Model limit of Claude Opus")).toHaveValue("5000");
    expect(within(await entry("Full")).getByRole("meter", { name: "Tokens of Full this month" })).toHaveClass("full");
  });

  it("sets a model limit with a PUT, stripped of separators, and removes it when emptied", async () => {
    const fake = fakeApi({
      ...listed({ models: [modelSonnet, { ...modelOpus, limit: 5000, used: 10 }] }),
      "PUT /api/admin/models/m-opus/limit": { status: 204 },
      "DELETE /api/admin/models/m-opus/limit": { status: 204 },
    });
    await openSettings();
    const opus = await entry("Claude Opus");
    const input = within(opus).getByLabelText("Model limit of Claude Opus");
    const save = within(opus).getByRole("button", { name: "Save the model limit of Claude Opus" });
    await userEvent.clear(input);
    await userEvent.type(input, "1,000,000");
    await userEvent.click(save);
    await vi.waitFor(() => expect(fake.find("PUT", "/api/admin/models/m-opus/limit")).toHaveLength(1));
    const [put] = fake.find("PUT", "/api/admin/models/m-opus/limit");
    expect(put.body).toEqual({ monthlyTokens: 1000000 });
    expect(put.headers.get("X-CSRF-Token")).toBe("csrf-123");
    // The list is read again, so the bar follows.
    await vi.waitFor(() => expect(fake.find("GET", "/api/admin/models").length).toBeGreaterThanOrEqual(2));
    await userEvent.clear(input);
    await userEvent.click(save);
    await vi.waitFor(() => expect(fake.find("DELETE", "/api/admin/models/m-opus/limit")).toHaveLength(1));
  });

  it("refuses a limit that is not a whole number, and shows the server's refusal", async () => {
    const fake = fakeApi({
      ...listed(),
      "PUT /api/admin/models/m-opus/limit": { status: 400, body: { error: "monthlyTokens must be a whole number from 1 to 1000000000000000" } },
    });
    await openSettings();
    const opus = await entry("Claude Opus");
    const input = within(opus).getByLabelText("Model limit of Claude Opus");
    await userEvent.type(input, "5M");
    await userEvent.click(within(opus).getByRole("button", { name: "Save the model limit of Claude Opus" }));
    expect(await within(opus).findByText("The limit is a whole number from 1 to 1000000000000000, or empty.")).toBeInTheDocument();
    expect(fake.find("PUT", "/api/admin/models/m-opus/limit")).toHaveLength(0);
    await userEvent.clear(input);
    await userEvent.type(input, "7");
    await userEvent.click(within(opus).getByRole("button", { name: "Save the model limit of Claude Opus" }));
    expect(await within(opus).findByRole("alert")).toHaveTextContent("monthlyTokens must be a whole number");
  });

  it("limits the config file's entry too", async () => {
    const config: ModelAdminView = { ...modelSonnet, id: "config", source: "config", default: true, name: "anthropic/claude-sonnet" };
    const fake = fakeApi({ ...listed({ canSetDefault: false, models: [config] }), "PUT /api/admin/models/config/limit": { status: 204 } });
    await openSettings();
    const row = await entry("anthropic/claude-sonnet");
    await userEvent.type(within(row).getByLabelText("Model limit of anthropic/claude-sonnet"), "900");
    await userEvent.click(within(row).getByRole("button", { name: "Save the model limit of anthropic/claude-sonnet" }));
    await vi.waitFor(() => expect(fake.find("PUT", "/api/admin/models/config/limit")).toHaveLength(1));
    expect(fake.find("PUT", "/api/admin/models/config/limit")[0].body).toEqual({ monthlyTokens: 900 });
  });

  it("shows a name, provider or model as text, never as HTML", async () => {
    const evil = { ...modelOpus, id: "m-evil", name: "<b>bold</b>", provider: "<img src=x onerror=alert(1)>", model: "<i>x</i>", usedIn: [] };
    fakeApi(listed({ models: [modelSonnet, evil] }));
    await openSettings();
    const row = await entry("<b>bold</b>");
    expect(row).toHaveTextContent("<img src=x onerror=alert(1)>");
    expect(document.querySelector("img")).toBeNull();
    expect(row.querySelector("i")).toBeNull();
    expect(row.querySelector("b b")).toBeNull();
  });

  it("adds a model with a POST of name, provider, model, base URL, key and teams may use, and lists the new list", async () => {
    let added = false;
    const ds = { ...modelOpus, id: "m-ds", name: "DeepSeek", provider: "deepseek", model: "deepseek-chat", usedIn: [] };
    const fake = fakeApi({
      ...routes(operator),
      "GET /api/admin/models": () => ({ body: added ? { ...models, models: [...models.models, ds] } : models }),
      "POST /api/admin/models": () => {
        added = true;
        return { status: 201, body: ds };
      },
    });
    await openSettings();
    const form = await openAddModel();
    const provider = within(form).getByLabelText("Provider");
    const options = within(provider)
      .getAllByRole("option")
      .map((o) => (o as HTMLOptionElement).value);
    expect(options).toEqual(expect.arrayContaining(["anthropic", "openai", "deepseek", "google", "openrouter", "groq", "mistral", "xai", "other"]));
    // Nothing is picked until the admin picks.
    expect(provider).toHaveValue("");
    await userEvent.type(within(form).getByLabelText("Name"), "  DeepSeek ");
    await userEvent.selectOptions(provider, "deepseek");
    await userEvent.type(within(form).getByLabelText("Model"), "deepseek-chat");
    await userEvent.type(within(form).getByLabelText("Base URL"), "https://api.deepseek.example.com");
    const key = within(form).getByLabelText("API key");
    // "off" doesn't stop a password manager filling the admin's own
    // sign-in here; "new-password" and the managers' opt-outs do.
    expect(key).toHaveAttribute("type", "password");
    expect(key).toHaveAttribute("autocomplete", "new-password");
    expect(key).toHaveAttribute("data-1p-ignore");
    expect(key).toHaveAttribute("data-lpignore", "true");
    await userEvent.type(key, "sk-first");
    await userEvent.click(within(form).getByRole("switch", { name: "Teams may use it" }));
    await userEvent.click(within(form).getByRole("button", { name: "Add model" }));
    const [post] = fake.find("POST", "/api/admin/models");
    expect(post.headers.get("X-CSRF-Token")).toBe("csrf-123");
    expect(post.body).toEqual({
      name: "DeepSeek",
      provider: "deepseek",
      model: "deepseek-chat",
      baseURL: "https://api.deepseek.example.com",
      apiKey: "sk-first",
      teamsMayUse: true,
    });
    expect(await entry("DeepSeek")).toBeInTheDocument();
    expect(await within(form).findByRole("status")).toHaveTextContent("Added DeepSeek.");
    // The form is empty again and the key is gone from the page.
    await vi.waitFor(() => expect(within(form).getByLabelText("API key")).toHaveValue(""));
    expect(within(form).getByLabelText("Model")).toHaveValue("");
    expect(within(form).getByLabelText("Name")).toHaveValue("");
    expect(within(form).getByRole("switch", { name: "Teams may use it" })).not.toBeChecked();
    expect(document.body.textContent).not.toContain("sk-first");
  });

  it("takes any other provider ID, and teams may not use the entry unless switched on", async () => {
    const fake = fakeApi({ ...listed(), "POST /api/admin/models": { status: 201, body: modelOpus } });
    await openSettings();
    const form = await openAddModel();
    expect(within(form).queryByLabelText("Provider ID")).not.toBeInTheDocument();
    await userEvent.type(within(form).getByLabelText("Name"), "Llama");
    await userEvent.selectOptions(within(form).getByLabelText("Provider"), "other");
    await userEvent.type(within(form).getByLabelText("Provider ID"), "together");
    await userEvent.type(within(form).getByLabelText("Model"), "llama");
    await userEvent.type(within(form).getByLabelText("API key"), "sk-t");
    await userEvent.click(within(form).getByRole("button", { name: "Add model" }));
    expect(fake.find("POST", "/api/admin/models")[0].body).toEqual({
      name: "Llama",
      provider: "together",
      model: "llama",
      baseURL: "",
      apiKey: "sk-t",
      teamsMayUse: false,
    });
  });

  it("leaves the non-secret fields to no password manager either", async () => {
    fakeApi(listed());
    await openSettings();
    const form = await openAddModel();
    // A password manager fills a saved username into the text field before
    // a password field: the Base URL once showed "admin".
    for (const label of ["Name", "Model", "Base URL"]) {
      const input = within(form).getByLabelText(label);
      expect(input).toHaveAttribute("autocomplete", "off");
      expect(input).toHaveAttribute("data-1p-ignore");
      expect(input).toHaveAttribute("data-lpignore", "true");
    }
  });

  it("shows the server's text when an add is refused", async () => {
    fakeApi({ ...listed(), "POST /api/admin/models": { status: 409, body: { error: "an entry with this name exists already" } } });
    await openSettings();
    const form = await openAddModel();
    await userEvent.type(within(form).getByLabelText("Name"), "Claude Sonnet");
    await userEvent.selectOptions(within(form).getByLabelText("Provider"), "anthropic");
    await userEvent.type(within(form).getByLabelText("Model"), "claude-sonnet");
    await userEvent.type(within(form).getByLabelText("API key"), "sk-x");
    await userEvent.click(within(form).getByRole("button", { name: "Add model" }));
    expect(await within(form).findByRole("alert")).toHaveTextContent("an entry with this name exists already");
  });

  it("changes the name of an entry and sends no key when none is typed: provider and model can't be edited", async () => {
    const fake = fakeApi({ ...listed(), "PUT /api/admin/models/m-opus": { body: modelOpus } });
    await openSettings();
    const row = await entry("Claude Opus");
    await userEvent.click(within(row).getByRole("button", { name: "Edit Claude Opus" }));
    const form = screen.getByRole("form", { name: "Edit Claude Opus" });
    expect(within(form).queryByLabelText("Provider")).not.toBeInTheDocument();
    expect(within(form).queryByLabelText("Model")).not.toBeInTheDocument();
    expect(within(form).getByLabelText("Base URL")).toHaveValue("https://llm.example.com/v1");
    // A key that is set is not shown, nor its input, until Replace.
    expect(within(form).queryByLabelText("New API key")).not.toBeInTheDocument();
    await userEvent.clear(within(form).getByLabelText("Name"));
    await userEvent.type(within(form).getByLabelText("Name"), "Opus backup ");
    await userEvent.click(within(form).getByRole("button", { name: "Save" }));
    // No key was typed, so none is sent.
    const [put] = fake.find("PUT", "/api/admin/models/m-opus");
    expect(put.headers.get("X-CSRF-Token")).toBe("csrf-123");
    expect(put.body).toEqual({ name: "Opus backup", baseURL: "https://llm.example.com/v1" });
    await vi.waitFor(() => expect(screen.queryByRole("form", { name: "Edit Claude Opus" })).not.toBeInTheDocument());
  });

  it("clears a base URL only with the key typed again: the stored key never goes to a new place", async () => {
    const fake = fakeApi({ ...listed(), "PUT /api/admin/models/m-opus": { body: modelOpus } });
    await openSettings();
    await userEvent.click(within(await entry("Claude Opus")).getByRole("button", { name: "Edit Claude Opus" }));
    const form = screen.getByRole("form", { name: "Edit Claude Opus" });
    await userEvent.clear(within(form).getByLabelText("Base URL"));
    await userEvent.click(within(form).getByRole("button", { name: "Save" }));
    expect(await within(form).findByText("Type the key again to use a new base URL.")).toBeInTheDocument();
    expect(fake.find("PUT", "/api/admin/models/m-opus")).toHaveLength(0);
    await userEvent.type(within(form).getByLabelText("New API key"), "sk-again");
    await userEvent.click(within(form).getByRole("button", { name: "Save" }));
    // An empty base URL clears it.
    expect(fake.find("PUT", "/api/admin/models/m-opus")[0].body).toEqual({ name: "Claude Opus", baseURL: "", apiKey: "sk-again" });
  });

  it("adds a model with its context window and max output, under the help lines", async () => {
    const fake = fakeApi({ ...listed(), "POST /api/admin/models": { status: 201, body: modelOpus } });
    await openSettings();
    const form = await openAddModel();
    expect(
      within(form).getByText(
        "Leave empty for models opencode knows. Set them for a model id it does not know: the context window from the provider's page.",
      ),
    ).toBeInTheDocument();
    expect(
      within(form).getByText(
        "The most one reply may need, thinking included. 64,000 is enough for reviews and scans. A provider that counts it against a rate limit throttles a higher value.",
      ),
    ).toBeInTheDocument();
    await userEvent.type(within(form).getByLabelText("Name"), "Big");
    await userEvent.selectOptions(within(form).getByLabelText("Provider"), "openai");
    await userEvent.type(within(form).getByLabelText("Model"), "big-1");
    await userEvent.type(within(form).getByLabelText("Context window"), "1,000,000");
    await userEvent.type(within(form).getByLabelText("Max output"), "64000");
    await userEvent.type(within(form).getByLabelText("API key"), "sk-b");
    await userEvent.click(within(form).getByRole("button", { name: "Add model" }));
    expect(fake.find("POST", "/api/admin/models")[0].body).toEqual({
      name: "Big",
      provider: "openai",
      model: "big-1",
      baseURL: "",
      contextWindow: 1000000,
      maxOutput: 64000,
      apiKey: "sk-b",
      teamsMayUse: false,
    });
  });

  it("edits the context window and max output, sending only what changed, and lists them as 1M / 64k", async () => {
    const big = { ...modelOpus, contextWindow: 1_000_000, maxOutput: 64_000 };
    const fake = fakeApi({ ...listed({ models: [modelSonnet, big] }), "PUT /api/admin/models/m-opus": { body: big } });
    await openSettings();
    const row = await entry("Claude Opus");
    expect(row).toHaveTextContent("1M / 64k");
    expect(await entry("Claude Sonnet")).not.toHaveTextContent("/ –");
    expect(within(await entry("Claude Sonnet")).queryByTitle("Context window / Max output")).not.toBeInTheDocument();
    await userEvent.click(within(row).getByRole("button", { name: "Edit Claude Opus" }));
    const form = screen.getByRole("form", { name: "Edit Claude Opus" });
    expect(within(form).getByLabelText("Context window")).toHaveValue("1000000");
    expect(within(form).getByLabelText("Max output")).toHaveValue("64000");
    // Renaming only sends neither value.
    await userEvent.type(within(form).getByLabelText("Name"), " 2");
    await userEvent.click(within(form).getByRole("button", { name: "Save" }));
    expect(fake.find("PUT", "/api/admin/models/m-opus")[0].body).toEqual({ name: "Claude Opus 2", baseURL: "https://llm.example.com/v1" });
    await vi.waitFor(() => expect(screen.queryByRole("form", { name: "Edit Claude Opus" })).not.toBeInTheDocument());
    // The server refuses one value alone, so emptying both sends null for both.
    await userEvent.click(within(await entry("Claude Opus")).getByRole("button", { name: "Edit Claude Opus" }));
    const again = screen.getByRole("form", { name: "Edit Claude Opus" });
    await userEvent.clear(within(again).getByLabelText("Context window"));
    await userEvent.clear(within(again).getByLabelText("Max output"));
    await userEvent.click(within(again).getByRole("button", { name: "Save" }));
    expect(fake.find("PUT", "/api/admin/models/m-opus")[1].body).toEqual({
      name: "Claude Opus",
      baseURL: "https://llm.example.com/v1",
      contextWindow: null,
      maxOutput: null,
    });
  });

  it("says on the model form when Jobs get no context window or max output", async () => {
    const off = "Jobs get no context window or max output for now: no pergent image supports this yet.";
    fakeApi(listed({ windowOff: off }));
    await openSettings();
    const form = await openAddModel();
    expect(within(form).getAllByText(off)).toHaveLength(1);
  });

  it("shows no such line when Jobs get the values", async () => {
    fakeApi(listed());
    await openSettings();
    const form = await openAddModel();
    expect(within(form).queryByText(/Jobs get no context window/)).not.toBeInTheDocument();
  });

  it("hands the compaction line to the add and edit forms, and gives a config file entry no box", async () => {
    const off = "Jobs do not compact for now: no pergent image supports this yet.";
    const fromConfig = { ...modelSonnet, id: "config", name: "From config", source: "config" as const, compaction: true };
    fakeApi(listed({ compactionOff: off, models: [fromConfig, modelOpus] }));
    await openSettings();
    const config = await entry("From config");
    expect(within(config).queryByRole("button", { name: "Edit From config" })).not.toBeInTheDocument();
    expect(within(config).queryByRole("checkbox")).not.toBeInTheDocument();
    expect(within(await openAddModel()).getByText(off)).toBeInTheDocument();
    await userEvent.click(within(await entry("Claude Opus")).getByRole("button", { name: "Edit Claude Opus" }));
    expect(within(screen.getByRole("form", { name: "Edit Claude Opus" })).getByText(off)).toBeInTheDocument();
  });

  it("refuses a context window that is not a whole number and sends nothing", async () => {
    const fake = fakeApi({ ...listed(), "POST /api/admin/models": { status: 201, body: modelOpus } });
    await openSettings();
    const form = await openAddModel();
    await userEvent.type(within(form).getByLabelText("Name"), "Big");
    await userEvent.selectOptions(within(form).getByLabelText("Provider"), "openai");
    await userEvent.type(within(form).getByLabelText("Model"), "big-1");
    await userEvent.type(within(form).getByLabelText("Context window"), "1M");
    await userEvent.type(within(form).getByLabelText("API key"), "sk-b");
    await userEvent.click(within(form).getByRole("button", { name: "Add model" }));
    expect(await within(form).findByRole("alert")).toHaveTextContent("Context window is a whole number of tokens, or empty.");
    expect(fake.find("POST", "/api/admin/models")).toHaveLength(0);
  });

  it("shows the server's text when only one of the two is set", async () => {
    fakeApi({
      ...listed(),
      "POST /api/admin/models": { status: 400, body: { error: "Set both Context window and Max output, or neither." } },
    });
    await openSettings();
    const form = await openAddModel();
    await userEvent.type(within(form).getByLabelText("Name"), "Big");
    await userEvent.selectOptions(within(form).getByLabelText("Provider"), "openai");
    await userEvent.type(within(form).getByLabelText("Model"), "big-1");
    await userEvent.type(within(form).getByLabelText("Max output"), "64000");
    await userEvent.type(within(form).getByLabelText("API key"), "sk-b");
    await userEvent.click(within(form).getByRole("button", { name: "Add model" }));
    expect(await within(form).findByRole("alert")).toHaveTextContent("Set both Context window and Max output, or neither.");
  });

  it("sends a replacement key from an empty password input, and forgets it", async () => {
    const fake = fakeApi({ ...listed(), "PUT /api/admin/models/m-opus": { body: modelOpus } });
    await openSettings();
    const row = await entry("Claude Opus");
    await userEvent.click(within(row).getByRole("button", { name: "Edit Claude Opus" }));
    const form = screen.getByRole("form", { name: "Edit Claude Opus" });
    await userEvent.click(within(form).getByRole("button", { name: "Replace" }));
    const key = within(form).getByLabelText("New API key");
    expect(key).toHaveAttribute("type", "password");
    expect(key).toHaveAttribute("autocomplete", "new-password");
    expect(key).toHaveValue("");
    await userEvent.type(key, "sk-new-key");
    await userEvent.click(within(form).getByRole("button", { name: "Save" }));
    expect(fake.find("PUT", "/api/admin/models/m-opus")[0].body).toEqual({
      name: "Claude Opus",
      baseURL: "https://llm.example.com/v1",
      apiKey: "sk-new-key",
    });
    await vi.waitFor(() => expect(screen.queryByLabelText("New API key")).not.toBeInTheDocument());
    expect(document.body.textContent).not.toContain("sk-new-key");
  });

  it("turns teams may use on with a PUT that keeps the base URL", async () => {
    const fake = fakeApi({ ...listed(), "PUT /api/admin/models/m-opus": { body: { ...modelOpus, teamsMayUse: true } } });
    await openSettings();
    const row = await entry("Claude Opus");
    const toggle = within(row).getByRole("switch", { name: "Teams may use Claude Opus" });
    expect(toggle).not.toBeChecked();
    await userEvent.click(toggle);
    const [put] = fake.find("PUT", "/api/admin/models/m-opus");
    expect(put.headers.get("X-CSRF-Token")).toBe("csrf-123");
    expect(put.body).toEqual({ baseURL: "https://llm.example.com/v1", teamsMayUse: true });
  });

  it("makes another model the default after a confirmation naming the repositories it moves", async () => {
    const confirm = vi.fn(() => true);
    vi.stubGlobal("confirm", confirm);
    const fake = fakeApi({
      ...routes(operator),
      "GET /api/admin/models": { body: models },
      "POST /api/admin/models/m-opus/default": {
        body: { ...models, models: [{ ...modelSonnet, default: false }, { ...modelOpus, default: true }] },
      },
    });
    await openSettings();
    const row = await entry("Claude Opus");
    await userEvent.click(within(row).getByRole("button", { name: "Set Claude Opus as default" }));
    expect(confirm).toHaveBeenCalledWith(expect.stringContaining("Claude Opus"));
    expect(confirm).toHaveBeenCalledWith(expect.stringContaining("3 repositories"));
    expect(fake.find("POST", "/api/admin/models/m-opus/default")[0].headers.get("X-CSRF-Token")).toBe("csrf-123");
    // The answer is the new list: the mark moved.
    await vi.waitFor(async () => expect(within(await entry("Claude Opus")).getByText("default")).toBeInTheDocument());
    expect(within(await entry("Claude Sonnet")).queryByText("default")).not.toBeInTheDocument();
  });

  it("changes nothing when the default's confirmation is refused", async () => {
    vi.stubGlobal("confirm", vi.fn(() => false));
    const fake = fakeApi(listed());
    await openSettings();
    const row = await entry("Claude Opus");
    await userEvent.click(within(row).getByRole("button", { name: "Set Claude Opus as default" }));
    expect(fake.find("POST", "/api/admin/models/m-opus/default")).toHaveLength(0);
  });

  it("offers neither set-as-default nor removal on the default entry", async () => {
    fakeApi(listed());
    await openSettings();
    const row = await entry("Claude Sonnet");
    expect(within(row).queryByRole("button", { name: /as default/ })).not.toBeInTheDocument();
    expect(within(row).queryByRole("button", { name: /^Remove/ })).not.toBeInTheDocument();
    expect(within(row).getByRole("button", { name: "Edit Claude Sonnet" })).toBeInTheDocument();
  });

  it("removes a model after a confirmation that names the models it leaves, and reads the list again", async () => {
    const confirm = vi.fn(() => true);
    vi.stubGlobal("confirm", confirm);
    let removed = false;
    const fake = fakeApi({
      ...routes(operator),
      "GET /api/admin/models": () => ({ body: removed ? { ...models, models: [modelSonnet] } : models }),
      "DELETE /api/admin/models/m-opus": () => {
        removed = true;
        return { status: 204 };
      },
    });
    await openSettings();
    const row = await entry("Claude Opus");
    await userEvent.click(within(row).getByRole("button", { name: "Remove Claude Opus" }));
    expect(confirm).toHaveBeenCalledWith(
      "Remove Claude Opus? Its key is deleted. Reviews will skip it in: main/acme/payments.",
    );
    expect(fake.find("DELETE", "/api/admin/models/m-opus")[0].headers.get("X-CSRF-Token")).toBe("csrf-123");
    await vi.waitFor(() => expect(screen.queryByRole("group", { name: "Claude Opus" })).not.toBeInTheDocument());
  });

  it("names nothing more in the confirmation of a model nothing uses", async () => {
    const confirm = vi.fn(() => false);
    vi.stubGlobal("confirm", confirm);
    fakeApi(listed({ models: [modelSonnet, { ...modelOpus, usedIn: [] }] }));
    await openSettings();
    await userEvent.click(within(await entry("Claude Opus")).getByRole("button", { name: "Remove Claude Opus" }));
    expect(confirm).toHaveBeenCalledWith("Remove Claude Opus? Its key is deleted.");
  });

  it("shows the server's text when a removal is refused", async () => {
    vi.stubGlobal("confirm", vi.fn(() => true));
    fakeApi({ ...listed(), "DELETE /api/admin/models/m-opus": { status: 500, body: { error: "could not save" } } });
    await openSettings();
    const row = await entry("Claude Opus");
    await userEvent.click(within(row).getByRole("button", { name: "Remove Claude Opus" }));
    expect(await within(row).findByRole("alert")).toHaveTextContent("could not save");
  });

  it("gives the config file's entry no controls but its limit, and says where to change it", async () => {
    const config: ModelAdminView = { ...modelSonnet, id: "config", source: "config", default: true, name: "anthropic/claude-sonnet" };
    fakeApi(listed({ canSetDefault: false, models: [config, { ...modelOpus, default: false }] }));
    await openSettings();
    const row = await entry("anthropic/claude-sonnet");
    expect(within(row).getByText("config file")).toHaveClass("badge", "cfg");
    expect(row).not.toHaveTextContent("from the config file");
    // Only its limits can be changed here: the model limit and the team limits. The row's own fold button opens it.
    const controls = within(row)
      .getAllByRole("button")
      .filter((e) => !e.hasAttribute("data-fold"));
    expect(controls.map((e) => e.getAttribute("aria-label") ?? e.textContent)).toEqual([
      "Save the model limit of anthropic/claude-sonnet",
      "Team limits (0)",
      "Test anthropic/claude-sonnet",
    ]);
    expect(within(row).queryByRole("switch")).not.toBeInTheDocument();
    // The config's llm: block is the default, but entries can still be
    // added, changed and removed.
    expect(screen.getByText(/llm: block/)).toBeInTheDocument();
    const other = await entry("Claude Opus");
    expect(within(other).queryByRole("button", { name: /as default/ })).not.toBeInTheDocument();
    expect(within(other).getByRole("button", { name: "Edit Claude Opus" })).toBeInTheDocument();
    expect(within(other).getByRole("button", { name: "Remove Claude Opus" })).toBeInTheDocument();
    expect(await openAddModel()).toBeInTheDocument();
  });

  it("tests each saved entry, the config file's too, with Test before Edit", async () => {
    const config: ModelAdminView = { ...modelSonnet, id: "config", source: "config", default: true, name: "anthropic/claude-sonnet" };
    const fake = fakeApi({
      ...listed({ canSetDefault: false, models: [config, modelOpus] }),
      [`POST ${paths.apiModelTest("config")}`]: { body: { ok: true, status: 200, ms: 1180, body: '{"ok":1}', reason: "" } },
      [`POST ${paths.apiModelTest("m-opus")}`]: { body: { ok: false, status: 0, ms: 30000, body: "", reason: "no answer in 30 seconds" } },
    });
    await openSettings();
    const cfg = await entry("anthropic/claude-sonnet");
    await userEvent.click(within(cfg).getByRole("button", { name: "Test anthropic/claude-sonnet" }));
    expect(await within(cfg).findByRole("status")).toHaveTextContent("Passed · 200 · 1.2 s");
    expect(within(cfg).getByText('{"ok":1}')).toBeInTheDocument();
    expect(cfg).toHaveTextContent("Sent from the pergent.sh server. Review Jobs may reach the provider by another network path.");
    const opus = await entry("Claude Opus");
    const buttons = within(opus)
      .getAllByRole("button")
      .filter((e) => !e.hasAttribute("data-fold"))
      .map((e) => e.getAttribute("aria-label") ?? e.textContent);
    expect(buttons.indexOf("Test Claude Opus")).toBe(buttons.indexOf("Edit Claude Opus") - 1);
    await userEvent.click(within(opus).getByRole("button", { name: "Test Claude Opus" }));
    expect(await within(opus).findByRole("status")).toHaveTextContent("No answer in 30 seconds · no answer · 30.0 s");
    expect(fake.find("POST", paths.apiModelTest("config"))[0].body).toBeUndefined();
    expect(fake.find("POST", paths.apiModelTest("m-opus"))).toHaveLength(1);
    // The result goes with the row's buttons: Edit closes it.
    await userEvent.click(within(opus).getByRole("button", { name: "Edit Claude Opus" }));
    expect(within(opus).queryByText(/no answer · 30\.0 s/)).not.toBeInTheDocument();
  });

  it("tests the edit form's values with the admin's form route", async () => {
    const fake = fakeApi({ ...listed(), [`POST ${paths.apiModelsTest}`]: { body: { ok: true, status: 200, ms: 500, body: "", reason: "" } } });
    await openSettings();
    await userEvent.click(within(await entry("Claude Opus")).getByRole("button", { name: "Edit Claude Opus" }));
    const form = screen.getByRole("form", { name: "Edit Claude Opus" });
    await userEvent.click(within(form).getByRole("button", { name: "Test" }));
    expect(await within(form).findByRole("status")).toHaveTextContent("Passed · 200 · 0.5 s");
    expect(fake.find("POST", paths.apiModelsTest)[0].body).toEqual({ id: "m-opus", baseURL: "https://llm.example.com/v1" });
  });

  it("tests the add form's values with the admin's form route", async () => {
    const fake = fakeApi({ ...listed(), [`POST ${paths.apiModelsTest}`]: { body: { ok: true, status: 200, ms: 500, body: "", reason: "" } } });
    await openSettings();
    const form = await openAddModel();
    await userEvent.selectOptions(within(form).getByLabelText("Provider"), "deepseek");
    await userEvent.type(within(form).getByLabelText("Model"), "deepseek-chat");
    await userEvent.type(within(form).getByLabelText("API key"), "sk-try");
    await userEvent.click(within(form).getByRole("button", { name: "Test" }));
    expect(await within(form).findByRole("status")).toHaveTextContent("Passed · 200 · 0.5 s");
    expect(fake.find("POST", paths.apiModelsTest)[0].body).toEqual({ provider: "deepseek", model: "deepseek-chat", baseURL: "", apiKey: "sk-try" });
    expect(fake.find("POST", "/api/admin/models")).toHaveLength(0);
  });

  it("shows a banner and the mark while an entry has one, and clears it", async () => {
    const until = "2026-11-21T14:00:00Z";
    const marked = { ...modelOpus, mark: { class: "quota" as const, until, setAt: until, live: true } };
    let cleared = false;
    const fake = fakeApi({
      ...routes(operator),
      "GET /api/admin/models": () => ({ body: { ...models, models: [modelSonnet, cleared ? modelOpus : marked] } }),
      "DELETE /api/admin/models/m-opus/mark": () => {
        cleared = true;
        return { status: 204 };
      },
    });
    await openSettings();
    const banner = await screen.findByRole("note", { name: "Marked models" });
    expect(banner).toHaveTextContent("Claude Opus: out of quota until 2026-11-21 14:00 UTC");
    const row = await entry("Claude Opus");
    expect(row).toHaveTextContent("Marked: out of quota until 2026-11-21 14:00 UTC");
    expect(within(await entry("Claude Sonnet")).queryByRole("button", { name: /Clear mark/ })).not.toBeInTheDocument();
    await userEvent.click(within(row).getByRole("button", { name: "Clear mark of Claude Opus" }));
    expect(fake.find("DELETE", "/api/admin/models/m-opus/mark")[0].headers.get("X-CSRF-Token")).toBe("csrf-123");
    await vi.waitFor(() => expect(screen.queryByRole("note", { name: "Marked models" })).not.toBeInTheDocument());
  });

  it("says so when the list is empty", async () => {
    fakeApi(listed({ models: [], followingDefault: 0 }));
    await openSettings();
    const list = await screen.findByRole("region", { name: "Model list" });
    expect(await within(list).findByText("No models yet. Add one with Add model; the first is the default.")).toBeInTheDocument();
  });

  it("explains which models teams may use", async () => {
    fakeApi(listed());
    await openSettings();
    const list = await screen.findByRole("region", { name: "Model list" });
    expect(list).toHaveTextContent("Teams can use only the models where Teams may use it is on.");
    expect(list).not.toHaveTextContent("teams may use on");
  });

  it("shows the error when the list can't be read", async () => {
    fakeApi({ ...routes(operator), "GET /api/admin/models": { status: 500, body: { error: "boom" } } });
    await openSettings();
    expect(await screen.findByText("boom")).toBeInTheDocument();
  });
});

describe("AdminSettings team limits", () => {
  const opusLimited: ModelAdminView = { ...modelOpus, limit: 5000, used: 4200, teamLimits: [{ teamId: 2, team: "Payments", limit: 400, used: 350 }] };
  const page = (extra: Parameters<typeof fakeApi>[0] = {}) =>
    fakeApi({
      ...routes(operator),
      "GET /api/admin/models": { body: { ...models, models: [modelSonnet, opusLimited] } },
      "GET /api/teams": { body: [teamPayments, teamEmpty] },
      ...extra,
    });
  // open unfolds the team limits of the entry name and returns the list.
  const open = async (name: string) => {
    const row = await screen.findByRole("group", { name });
    await userEvent.click(within(row).getByRole("button", { name: /^Team limits/ }));
    return within(row).getByRole("group", { name: `Team limits on ${name}` });
  };

  it("folds the team limits until opened, then lists each with its team's tokens", async () => {
    const fake = page();
    await openSettings();
    const row = await screen.findByRole("group", { name: "Claude Opus" });
    const toggle = within(row).getByRole("button", { name: "Team limits (1)" });
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    expect(within(row).queryByRole("group", { name: "Team limits on Claude Opus" })).not.toBeInTheDocument();
    // The teams are read only when the list is opened.
    expect(fake.find("GET", "/api/teams")).toHaveLength(0);
    await userEvent.click(toggle);
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    const payments = within(within(row).getByRole("group", { name: "Team limits on Claude Opus" })).getByRole("group", { name: "Team Payments" });
    expect(payments).toHaveTextContent("Tokens this month: 350 of 400");
    expect(within(payments).getByRole("meter", { name: "Tokens of Payments on Claude Opus this month" })).toHaveClass("warn");
    expect(within(payments).getByLabelText("Limit of Payments on Claude Opus")).toHaveValue("400");
    expect(within(await screen.findByRole("group", { name: "Claude Sonnet" })).getByRole("button", { name: "Team limits (0)" })).toBeInTheDocument();
  });

  it("changes and removes a team's limit with the admin routes", async () => {
    const fake = page({
      "PUT /api/admin/models/m-opus/team-limits/2": { status: 204 },
      "DELETE /api/admin/models/m-opus/team-limits/2": { status: 204 },
    });
    await openSettings();
    const payments = within(await open("Claude Opus")).getByRole("group", { name: "Team Payments" });
    const input = within(payments).getByLabelText("Limit of Payments on Claude Opus");
    await userEvent.clear(input);
    await userEvent.type(input, "800");
    await userEvent.click(within(payments).getByRole("button", { name: "Save the limit of Payments on Claude Opus" }));
    await vi.waitFor(() => expect(fake.find("PUT", "/api/admin/models/m-opus/team-limits/2")).toHaveLength(1));
    expect(fake.find("PUT", "/api/admin/models/m-opus/team-limits/2")[0].body).toEqual({ monthlyTokens: 800 });
    await userEvent.click(within(payments).getByRole("button", { name: "Remove the limit of Payments on Claude Opus" }));
    await vi.waitFor(() => expect(fake.find("DELETE", "/api/admin/models/m-opus/team-limits/2")).toHaveLength(1));
  });

  it("adds a limit for a team that has none, and offers no team twice", async () => {
    const fake = page({ "PUT /api/admin/models/m-opus/team-limits/3": { status: 204 } });
    await openSettings();
    const list = await open("Claude Opus");
    const pick = await within(list).findByRole("combobox", { name: "Team to limit on Claude Opus" });
    // Payments has a limit on it already: only Platform is offered.
    expect(within(pick).getAllByRole("option").map((o) => o.textContent)).toEqual(["Pick a team", "Platform"]);
    const add = within(list).getByRole("button", { name: "Add a team limit on Claude Opus" });
    await userEvent.click(add);
    expect(within(list).getByText("Pick a team and type its limit: a whole number from 1 to 1000000000000000.")).toBeInTheDocument();
    expect(fake.find("PUT", "/api/admin/models/m-opus/team-limits/3")).toHaveLength(0);
    await userEvent.selectOptions(pick, "Platform");
    await userEvent.type(within(list).getByLabelText("New team limit on Claude Opus"), "300");
    await userEvent.click(add);
    await vi.waitFor(() => expect(fake.find("PUT", "/api/admin/models/m-opus/team-limits/3")).toHaveLength(1));
    expect(fake.find("PUT", "/api/admin/models/m-opus/team-limits/3")[0].body).toEqual({ monthlyTokens: 300 });
  });

  it("shows the error when the teams can't be read", async () => {
    page({ "GET /api/teams": { status: 500, body: { error: "boom" } } });
    await openSettings();
    expect(await within(await open("Claude Opus")).findByRole("alert")).toHaveTextContent("boom");
  });
});

describe("AdminSettings review models", () => {
  const chain: ChainView = { ...chainGlobal, entries: [entryConfig, entrySonnet], choices: [choice(entrySonnet), choice(entryOpus)] };

  it("names the cards Review models and Model list, with the help line, and no model names in the title", async () => {
    fakeApi({ ...routes(operator), "GET /api/admin/chain": { body: chain } });
    await openSettings();
    const review = await screen.findByRole("region", { name: "Review models" });
    await within(review).findAllByText("Claude Sonnet");
    expect(within(review).getByRole("button", { name: /^Review models/ })).toHaveTextContent(/^Review models$/);
    expect(review).toHaveTextContent("Tried in order. If one fails or hits its limit, the next one is used.");
    const models = await screen.findByRole("region", { name: "Model list" });
    expect(models).not.toHaveTextContent("Tried in order");
    for (const box of [review, models]) {
      expect(within(box).getByRole("heading", { level: 2 })).not.toHaveTextContent(/chain/i);
    }
  });

  it("shows the global review models with the config file's model in front", async () => {
    fakeApi({ ...routes(operator), "GET /api/admin/chain": { body: chain } });
    await openSettings();
    const card = await screen.findByRole("region", { name: "Review models" });
    const list = await within(card).findByRole("list", { name: "Review models" });
    expect(within(list).getAllByRole("listitem").map((r) => r.querySelector("b")?.textContent)).toEqual(["openai/gpt-5", "Claude Sonnet"]);
    expect(within(within(list).getAllByRole("listitem")[0]).getByText("config file")).toHaveClass("badge", "cfg");
  });

  it("global: Review models has no Clear", async () => {
    fakeApi({ ...routes(operator), "GET /api/admin/chain": { body: chain } });
    await openSettings();
    const card = await screen.findByRole("region", { name: "Review models" });
    expect(await within(card).findByRole("list", { name: "Review models" })).toBeInTheDocument();
    expect(within(card).queryByRole("button", { name: /^Clear$|Inherit again/ })).not.toBeInTheDocument();
    const labels = [...document.querySelectorAll("[aria-label]")].map((e) => e.getAttribute("aria-label") ?? "");
    expect(labels.filter((l) => /chain/i.test(l))).toEqual([]);
  });

  it("saves the review models with a PUT of their entries, and shows the answer", async () => {
    const saved: ChainView = { ...chain, entries: [entryConfig, { ...entrySonnet, position: 2 }, { ...entryOpus, position: 3 }] };
    const fake = fakeApi({ ...routes(operator), "GET /api/admin/chain": { body: chain }, "PUT /api/admin/chain": { body: saved } });
    await openSettings();
    const card = await screen.findByRole("region", { name: "Review models" });
    await userEvent.selectOptions(await within(card).findByRole("combobox", { name: "Choose a model to add" }), "Claude Opus (global)");
    await userEvent.click(within(card).getByRole("button", { name: "Add" }));
    await userEvent.click(within(card).getByRole("button", { name: "Save" }));
    const [put] = fake.find("PUT", "/api/admin/chain");
    expect(put.headers.get("X-CSRF-Token")).toBe("csrf-123");
    expect(put.body).toEqual({
      entries: [
        { source: "global", id: "m-sonnet" },
        { source: "global", id: "m-opus" },
      ],
    });
    expect(await within(card).findByRole("status")).toHaveTextContent("Saved.");
  });

  it("shows the server's text when a save is refused", async () => {
    fakeApi({
      ...routes(operator),
      "GET /api/admin/chain": { body: chain },
      "PUT /api/admin/chain": { status: 400, body: { error: "a model list holds at most 5 models" } },
    });
    await openSettings();
    const card = await screen.findByRole("region", { name: "Review models" });
    await userEvent.click(await within(card).findByRole("button", { name: "Save" }));
    expect(await within(card).findByRole("alert")).toHaveTextContent("a model list holds at most 5 models");
  });

  it("clears a mark from the review models with the admin route", async () => {
    const marked = { ...entrySonnet, state: "exhausted" as const, class: "quota" as const, until: "2026-11-21T14:00:00Z", canClear: true };
    const fake = fakeApi({
      ...routes(operator),
      "GET /api/admin/chain": { body: { ...chain, entries: [entryConfig, marked] } },
      "DELETE /api/admin/models/m-sonnet/mark": { status: 204 },
    });
    await openSettings();
    const card = await screen.findByRole("region", { name: "Review models" });
    await userEvent.click(await within(card).findByRole("button", { name: "Clear mark of Claude Sonnet" }));
    expect(fake.find("DELETE", "/api/admin/models/m-sonnet/mark")).toHaveLength(1);
  });
});

describe("AdminSettings access", () => {
  it("isn't shown to a viewer", async () => {
    const fake = fakeApi({ "GET /api/me": { body: viewer } });
    renderApp("/admin/settings");
    expect(await screen.findByRole("heading", { name: "Not found" })).toBeInTheDocument();
    expect(fake.find("GET", "/api/admin/defaults")).toHaveLength(0);
    expect(fake.find("GET", "/api/admin/models")).toHaveLength(0);
    expect(fake.find("GET", "/api/admin/substrate")).toHaveLength(0);
  });
});

describe("AdminSettings: no chain B", () => {
  it("has no global chain B card, and asks for no panel chain", async () => {
    const fake = fakeApi(routes(operator));
    await openSettings();
    const card = await screen.findByRole("region", { name: "Review models" });
    // The list names it.
    expect((await within(card).findAllByText("Claude Sonnet")).length).toBeGreaterThan(0);
    expect(document.body).not.toHaveTextContent(/\bchain B\b/i);
    expect(fake.calls.filter((c) => c.url.includes("panel-chain"))).toHaveLength(0);
  });
});

describe("AdminSettings folding", () => {
  // render waits for the page with every card still folded.
  const render = async () => {
    const r = renderApp("/admin/settings");
    await screen.findByRole("heading", { name: "Global settings", level: 1 });
    await waitFor(() => expect(screen.queryByText("Loading…")).not.toBeInTheDocument());
    return r;
  };
  const title = (name: RegExp) => screen.getByRole("button", { name });

  it("starts with Reviews open and the other cards folded, each with its title alone", async () => {
    fakeApi(routes(operator));
    await render();
    expect(title(/^Reviews/)).toHaveAttribute("aria-expanded", "true");
    // Nothing changed yet: no save bar.
    expect(screen.queryByRole("region", { name: "Unsaved changes" })).not.toBeInTheDocument();
    for (const card of ["Linked repositories", "Comment layout", "Skills", "Rule sets", "Review Job", "Review models"]) {
      expect(title(new RegExp(`^${card}`))).toHaveAttribute("aria-expanded", "false");
    }
    expect(title(/^Comment footer/)).toHaveAttribute("aria-expanded", "false");
    expect(title(/^Model list/)).toHaveAttribute("aria-expanded", "false");
    // No summary after a title: only a badge where the config file gives the value.
    expect(title(/^Linked repositories/)).toHaveTextContent(/^Linked repositories\s*config file$/);
    expect(title(/^Comment layout/)).toHaveTextContent(/^Comment layout\s*config file$/);
    for (const card of ["Reviews", "Skills", "Rule sets", "Review Job", "Comment footer", "Model list"]) {
      expect(title(new RegExp(`^${card}`))).toHaveTextContent(new RegExp(`^${card}$`));
    }
    await within(screen.getByRole("region", { name: "Review models" })).findAllByText("Claude Sonnet");
    expect(title(/^Review models/)).toHaveTextContent(/^Review models$/);
    // A folded card's fields are out of reach until it is opened.
    expect(screen.queryByRole("textbox", { name: "Text" })).not.toBeInTheDocument();
    await userEvent.click(title(/^Comment footer/));
    expect(title(/^Comment footer/)).toHaveAttribute("aria-expanded", "true");
    expect(screen.getByRole("textbox", { name: "Text" })).toBeInTheDocument();
    expect(inSaveBar(screen.getByRole("button", { name: "Save footer" }))).toBe(true);
    await userEvent.click(title(/^Comment footer/));
    expect(screen.queryByRole("textbox", { name: "Text" })).not.toBeInTheDocument();
  });

  it("shows a model as one line, and its details and controls once opened", async () => {
    fakeApi({ ...routes(operator), "GET /api/admin/models": { body: { ...models, models: [{ ...modelSonnet, used: 1234 }, { ...modelOpus, limit: 5000, used: 4200 }] } } });
    await render();
    await userEvent.click(title(/^Model list/));
    const opus = screen.getByRole("group", { name: "Claude Opus" });
    const head = within(opus).getByRole("button", { name: /Claude Opus/ });
    expect(head).toHaveAttribute("aria-expanded", "false");
    expect(head).toHaveTextContent("anthropic / claude-opus");
    expect(head).toHaveTextContent("4,200 of 5,000 tokens this month");
    expect(within(screen.getByRole("group", { name: "Claude Sonnet" })).getByRole("button", { name: /Claude Sonnet/ })).toHaveTextContent(
      "1,234 tokens this month",
    );
    expect(within(opus).queryByRole("button", { name: "Edit Claude Opus" })).not.toBeInTheDocument();
    await userEvent.click(head);
    expect(within(opus).getByRole("button", { name: "Edit Claude Opus" })).toBeInTheDocument();
    expect(within(opus).getByLabelText("Model limit of Claude Opus")).toHaveValue("5000");
  });

  it("opens Add a model inside the Model list card from its title, and Cancel closes it", async () => {
    fakeApi(routes(operator));
    await render();
    const card = screen.getByRole("region", { name: "Model list" });
    await userEvent.click(within(card).getByRole("button", { name: "Add model" }));
    // The card unfolds with the form at its foot; the title's button hides while it is open.
    expect(title(/^Model list/)).toHaveAttribute("aria-expanded", "true");
    const form = within(card).getByRole("form", { name: "Add a model" });
    expect(inSaveBar(within(card).getByRole("button", { name: "Add model" }))).toBe(true);
    await userEvent.click(within(form).getByRole("button", { name: "Cancel" }));
    expect(within(card).queryByRole("form", { name: "Add a model" })).not.toBeInTheDocument();
    expect(within(card).getByRole("button", { name: "Add model" })).toBeInTheDocument();
  });

  it("waits for a changed limit before Save, and saves on Enter too", async () => {
    const fake = fakeApi({
      ...routes(operator),
      "GET /api/admin/models": { body: { ...models, models: [modelSonnet, { ...modelOpus, limit: 5000, used: 10 }] } },
      "PUT /api/admin/models/m-opus/limit": { status: 204 },
    });
    await openSettings();
    const opus = screen.getByRole("group", { name: "Claude Opus" });
    const save = within(opus).getByRole("button", { name: "Save the model limit of Claude Opus" });
    expect(save).toBeDisabled();
    const input = within(opus).getByLabelText("Model limit of Claude Opus");
    await userEvent.type(input, "0{Enter}");
    await waitFor(() => expect(fake.find("PUT", "/api/admin/models/m-opus/limit")).toHaveLength(1));
    expect(fake.find("PUT", "/api/admin/models/m-opus/limit")[0].body).toEqual({ monthlyTokens: 50000 });
  });

  it("puts Save in the card's save bar", async () => {
    fakeApi(routes(operator));
    await openSettings();
    const card = screen.getByRole("region", { name: "Review models" });
    expect(inSaveBar(within(card).getByRole("button", { name: "Save" }))).toBe(true);
  });
});

describe("AdminSettings security scan models", () => {
  const scanCard = () => screen.findByRole("region", { name: "Security scan" });
  const scan: ChainView = { ...chainGlobal, source: "global", entries: [entrySonnet, entryOpus], choices: [choice(entryConfig), choice(entrySonnet), choice(entryOpus)] };

  it("puts Security scan after Review models and the knowledge base, folded to On and the names in order", async () => {
    fakeApi({ ...routes(operator), "GET /api/admin/security/chain": { body: scan } });
    renderApp("/admin/settings");
    await screen.findByRole("heading", { name: "Global settings", level: 1 });
    const card = await scanCard();
    const head = within(card).getByRole("button", { name: /^Security scan/ });
    // The folded card holds the switch and the models, and its title is the title alone.
    await within(card).findAllByText("Claude Opus");
    expect(head).toHaveTextContent(/^Security scan$/);
    const review = await screen.findByRole("region", { name: "Review models" });
    expect(review.nextElementSibling).toHaveAccessibleName("Knowledge base");
    expect(review.nextElementSibling?.nextElementSibling).toBe(card);
  });

  it("shows same as review models with no list, and saves on the admin path", async () => {
    const fake = fakeApi({
      ...routes(operator),
      "GET /api/admin/security/chain": { body: { ...chainGlobal, source: "chain", entries: [entrySonnet], choices: scan.choices } },
      "PUT /api/admin/security/chain": { body: scan },
    });
    await openSettings();
    const card = await scanCard();
    expect(await within(card).findByText("same as review models")).toBeInTheDocument();
    await userEvent.click(within(card).getByRole("button", { name: "Edit scan models" }));
    await userEvent.selectOptions(await within(card).findByRole("combobox", { name: "Choose a model to add" }), "Claude Opus (global)");
    await userEvent.click(within(card).getByRole("button", { name: "Add" }));
    await userEvent.click(within(card).getByRole("button", { name: "Save" }));
    await vi.waitFor(() => expect(fake.find("PUT", "/api/admin/security/chain")).toHaveLength(1));
    expect(fake.find("PUT", "/api/admin/security/chain")[0].body).toEqual({
      entries: [
        { source: "global", id: "m-sonnet" },
        { source: "global", id: "m-opus" },
      ],
    });    // The global page's own scan list is custom.
    expect(await within(card).findByText("custom")).toBeInTheDocument();
    // Clear's confirm names the next step: there is no level above global.
    const confirm = vi.fn(() => false);
    vi.stubGlobal("confirm", confirm);
    await userEvent.click(within(card).getByRole("button", { name: "Clear scan models" }));
    expect(confirm).toHaveBeenCalledWith("Clear these scan models? Scans then use the review models.");
  });

  it("holds a config file model like any other: it is sent, not pinned or dropped", async () => {
    const fake = fakeApi({
      ...routes(operator),
      "GET /api/admin/security/chain": { body: { ...chainGlobal, source: "chain", entries: [], choices: [choice(entryConfig), choice(entrySonnet)] } },
      "PUT /api/admin/security/chain": { body: scan },
    });
    await openSettings();
    const card = await scanCard();
    await userEvent.click(await within(card).findByRole("button", { name: "Edit scan models" }));
    await userEvent.selectOptions(await within(card).findByRole("combobox", { name: "Choose a model to add" }), "openai/gpt-5 (global)");
    await userEvent.click(within(card).getByRole("button", { name: "Add" }));
    await userEvent.click(within(card).getByRole("button", { name: "Save" }));
    await vi.waitFor(() => expect(fake.find("PUT", "/api/admin/security/chain")).toHaveLength(1));
    expect(fake.find("PUT", "/api/admin/security/chain")[0].body).toEqual({ entries: [{ source: "global", id: "config" }] });
  });
});

describe("AdminSettings Substrate", () => {
  afterEach(() => vi.restoreAllMocks());
  const card = () => screen.findByRole("region", { name: "Substrate" });
  const path = "/api/admin/substrate";
  const advanced = (c: HTMLElement) => within(c).getByRole("button", { name: "Advanced" });
  const saveButton = (c: HTMLElement) => within(c).getByRole("button", { name: "Save Substrate" });
  const gets = (fake: ReturnType<typeof fakeApi>) => fake.find("GET", path).length;

  it("shows only the atespace and the switch, with the rest under Advanced and its defaults", async () => {
    fakeApi(routes());
    await openSettings();
    const c = await card();
    expect(within(c).getByLabelText("Atespace")).toBeVisible();
    expect(within(c).getByRole("switch", { name: "Turn on Substrate" })).not.toBeChecked();
    expect(advanced(c)).toHaveAttribute("aria-expanded", "false");
    expect(within(c).queryByRole("textbox", { name: "Address" })).not.toBeInTheDocument();
    expect(within(c).getByText("pergent-jobs")).toBeInTheDocument();
    await userEvent.click(advanced(c));
    expect(advanced(c)).toHaveAttribute("aria-expanded", "true");
    expect(within(c).getByRole("textbox", { name: "Address" })).toHaveAttribute("placeholder", "api.ate-system.svc:443");
    expect(within(c).getByRole("textbox", { name: "Callback URL" })).toHaveAttribute("placeholder", "https://pergent.example.com");
    expect(within(c).getByRole("textbox", { name: "Worker labels" })).toBeVisible();
    expect(within(c).getByText(/Empty uses api\.ate-system\.svc:443/)).toBeInTheDocument();
  });

  it("saves the atespace and the switch in one request, with empty fields empty", async () => {
    const fake = fakeApi({ ...routes(), [`PUT ${path}`]: { body: { ...substrateOff, enabled: true, atespace: "team-a" } } });
    await openSettings();
    const c = await card();
    await userEvent.type(within(c).getByLabelText("Atespace"), " team-a ");
    await userEvent.click(within(c).getByRole("switch", { name: "Turn on Substrate" }));
    await userEvent.click(saveButton(c));
    expect(await within(c).findByRole("status")).toHaveTextContent("Saved. Substrate is on.");
    const [put] = fake.find("PUT", path);
    expect(put.headers.get("X-CSRF-Token")).toBe("csrf-123");
    expect(put.body).toEqual({ enabled: true, atespace: "team-a", address: "", callbackUrl: "", workerLabels: {} });
  });

  it("saves the fields with the switch off, reads the card again, and never says ready", async () => {
    const fake = fakeApi({ ...routes(), [`PUT ${path}`]: { body: { ...substrateOff, atespace: "team-a", problems: [] } } });
    await openSettings();
    const c = await card();
    const before = gets(fake);
    await userEvent.type(within(c).getByLabelText("Atespace"), "team-a");
    await userEvent.click(saveButton(c));
    expect(await within(c).findByRole("status")).toHaveTextContent("Saved. Substrate is off.");
    expect(fake.find("PUT", path)[0].body).toMatchObject({ enabled: false, atespace: "team-a" });
    await vi.waitFor(() => expect(gets(fake)).toBe(before + 1));
    expect(within(c).queryByText(/\bready\b/i)).not.toBeInTheDocument();
  });

  it("sends the advanced values and the worker labels as typed", async () => {
    const fake = fakeApi({ ...routes(), [`PUT ${path}`]: { body: substrateOff } });
    await openSettings();
    const c = await card();
    await userEvent.type(within(c).getByLabelText("Atespace"), "team-a");
    await userEvent.click(advanced(c));
    await userEvent.type(within(c).getByRole("textbox", { name: "Address" }), "substrate.example.com:443");
    await userEvent.type(within(c).getByRole("textbox", { name: "Callback URL" }), "https://cb.example.com");
    await userEvent.type(within(c).getByRole("textbox", { name: "Worker labels" }), "pool=fast{enter}zone = a{enter}{enter}");
    await userEvent.click(saveButton(c));
    await within(c).findByRole("status");
    expect(fake.find("PUT", path)[0].body).toEqual({
      enabled: false,
      atespace: "team-a",
      address: "substrate.example.com:443",
      callbackUrl: "https://cb.example.com",
      workerLabels: { pool: "fast", zone: "a" },
    });
  });

  it("explains a label line that can't be read, next to the field, and sends nothing", async () => {
    const fake = fakeApi({ ...routes(), [`PUT ${path}`]: { body: substrateOff } });
    await openSettings();
    const c = await card();
    await userEvent.click(advanced(c));
    const labels = within(c).getByRole("textbox", { name: "Worker labels" });
    await userEvent.type(labels, "pool=fast{enter}broken{enter}=x{enter}pool=slow");
    await userEvent.click(saveButton(c));
    const problems = await within(c).findAllByText(/^Line \d/);
    expect(problems.map((p) => p.textContent)).toEqual([
      "Line 2 has no =. Write it as key=value.",
      "Line 3 has no name before the =.",
      "Line 4 names pool twice.",
    ]);
    expect(labels).toHaveAccessibleDescription(/Line 2 has no =/);
    expect(fake.find("PUT", path)).toHaveLength(0);
  });

  it("refuses more than 10 labels before sending", async () => {
    const fake = fakeApi(routes());
    await openSettings();
    const c = await card();
    await userEvent.click(advanced(c));
    const lines = Array.from({ length: 11 }, (_, i) => `k${i}=v`).join("{enter}");
    await userEvent.type(within(c).getByRole("textbox", { name: "Worker labels" }), lines);
    await userEvent.click(saveButton(c));
    expect(await within(c).findByText("Use at most 10 labels. There are 11.")).toBeInTheDocument();
    expect(fake.find("PUT", path)).toHaveLength(0);
  });

  it("lists every problem of a refused save in the server's words, and opens Advanced when a value there is set", async () => {
    fakeApi({
      ...routes(),
      [`PUT ${path}`]: {
        status: 400,
        body: {
          error: "Substrate was not turned on and nothing was saved. Fix these problems first.",
          problems: ["The address is not a host and port.", "The token file is missing.", "The cluster has no Substrate CA."],
        },
      },
    });
    await openSettings();
    const c = await card();
    await userEvent.type(within(c).getByLabelText("Atespace"), "team-a");
    await userEvent.click(advanced(c));
    await userEvent.type(within(c).getByRole("textbox", { name: "Address" }), "bad");
    await userEvent.click(advanced(c));
    expect(advanced(c)).toHaveAttribute("aria-expanded", "false");
    await userEvent.click(within(c).getByRole("switch", { name: "Turn on Substrate" }));
    await userEvent.click(saveButton(c));
    const alert = await within(c).findByRole("alert");
    expect(alert).toHaveTextContent("Substrate was not turned on and nothing was saved. Fix these problems first.");
    expect(within(alert).getAllByRole("listitem").map((li) => li.textContent)).toEqual([
      "The address is not a host and port.",
      "The token file is missing.",
      "The cluster has no Substrate CA.",
    ]);
    expect(advanced(c)).toHaveAttribute("aria-expanded", "true");
    // The typed values stay.
    expect(within(c).getByLabelText("Atespace")).toHaveValue("team-a");
    expect(within(c).getByRole("switch", { name: "Turn on Substrate" })).toBeChecked();
  });

  it("leaves Advanced alone when a refused save has no value there", async () => {
    fakeApi({ ...routes(), [`PUT ${path}`]: { status: 400, body: { error: "Nothing was saved.", problems: ["The atespace is empty."] } } });
    await openSettings();
    const c = await card();
    await userEvent.click(saveButton(c));
    expect(await within(c).findByText("The atespace is empty.")).toBeInTheDocument();
    expect(advanced(c)).toHaveAttribute("aria-expanded", "false");
  });

  it("shows the problems on the card when it is on and the server finds something broken", async () => {
    fakeApi({
      ...routes(),
      [`GET ${path}`]: { body: { ...substrateOff, enabled: true, atespace: "team-a", problems: ["The cluster has no Substrate CA."] } },
    });
    await openSettings();
    const c = await card();
    expect(await within(c).findByText("The cluster has no Substrate CA.")).toBeInTheDocument();
    expect(within(c).getByText(/Substrate is on, but/)).toBeInTheDocument();
  });

  it("shows no problem list while it is off", async () => {
    fakeApi({ ...routes(), [`GET ${path}`]: { body: { ...substrateOff, problems: ["The atespace is empty."] } } });
    await openSettings();
    const c = await card();
    await within(c).findByLabelText("Atespace");
    expect(within(c).queryByText("The atespace is empty.")).not.toBeInTheDocument();
  });

  it("asks before turning it off, and saves nothing when you say no", async () => {
    const on = { ...substrateOff, enabled: true, atespace: "team-a" };
    const fake = fakeApi({ ...routes(), [`GET ${path}`]: { body: on }, [`PUT ${path}`]: { body: substrateOff } });
    const confirm = vi.spyOn(window, "confirm").mockReturnValue(false);
    await openSettings();
    const c = await card();
    await userEvent.click(await within(c).findByRole("switch", { name: "Turn on Substrate" }));
    await userEvent.click(saveButton(c));
    expect(confirm).toHaveBeenCalledWith("Repositories set to Substrate will run as Jobs until you turn this back on.");
    expect(fake.find("PUT", path)).toHaveLength(0);
    // Cancel puts the switch back to what is stored.
    expect(within(c).getByRole("switch", { name: "Turn on Substrate" })).toBeChecked();
    await userEvent.click(within(c).getByRole("switch", { name: "Turn on Substrate" }));
    confirm.mockReturnValue(true);
    await userEvent.click(saveButton(c));
    await within(c).findByRole("status");
    expect(fake.find("PUT", path)[0].body).toEqual({ enabled: false, atespace: "team-a", address: "", callbackUrl: "", workerLabels: {} });
  });

  it("does not ask when it was off already", async () => {
    fakeApi({ ...routes(), [`PUT ${path}`]: { body: substrateOff } });
    const confirm = vi.spyOn(window, "confirm");
    await openSettings();
    const c = await card();
    await userEvent.click(saveButton(c));
    await within(c).findByRole("status");
    expect(confirm).not.toHaveBeenCalled();
  });


  const keyOf = ["admin-substrate"];

  it("says its own old runs, not actors", async () => {
    fakeApi(routes());
    await openSettings();
    const c = await card();
    expect(within(c).getByText(/pergent\.sh deletes its own old runs there/)).toBeInTheDocument();
    expect(within(c).getByLabelText("Atespace")).not.toHaveAttribute("maxlength");
  });

  it("follows a newer stored value while the form is clean", async () => {
    fakeApi(routes());
    const r = await openSettings();
    const c = await card();
    expect(within(c).getByLabelText("Atespace")).toHaveValue("");
    r.client.setQueryData(keyOf, { ...substrateOff, atespace: "team-b" });
    await vi.waitFor(() => expect(within(c).getByLabelText("Atespace")).toHaveValue("team-b"));
  });

  it("keeps what is typed when the stored value changes, says so, and can take the stored value", async () => {
    const fake = fakeApi({ ...routes(), [`PUT ${path}`]: { body: substrateOff } });
    const r = await openSettings();
    const c = await card();
    await userEvent.type(within(c).getByLabelText("Atespace"), "mine");
    expect(within(c).queryByText(/changed while you were editing/)).not.toBeInTheDocument();
    r.client.setQueryData(keyOf, { ...substrateOff, atespace: "team-b" });
    expect(await within(c).findByText(/changed while you were editing/)).toBeInTheDocument();
    expect(within(c).getByLabelText("Atespace")).toHaveValue("mine");
    await userEvent.click(within(c).getByRole("button", { name: "Use the saved values" }));
    await vi.waitFor(() => expect(within(c).getByLabelText("Atespace")).toHaveValue("team-b"));
    expect(within(c).queryByText(/changed while you were editing/)).not.toBeInTheDocument();
    expect(fake.find("PUT", path)).toHaveLength(0);
  });

  it("clears an old Saved line and an old problem list when a new save starts", async () => {
    let n = 0;
    fakeApi({
      ...routes(),
      [`PUT ${path}`]: () => (n++ === 0 ? { body: substrateOff } : { status: 400, body: { error: "Nothing was saved.", problems: ["The atespace is empty."] } }),
    });
    await openSettings();
    const c = await card();
    await userEvent.click(saveButton(c));
    expect(await within(c).findByRole("status")).toHaveTextContent("Saved.");
    await userEvent.click(saveButton(c));
    expect(await within(c).findByText("The atespace is empty.")).toBeInTheDocument();
    expect(within(c).queryByRole("status")).not.toBeInTheDocument();
    // A label problem stops the next save before it is sent: the old list goes.
    await userEvent.click(advanced(c));
    await userEvent.type(within(c).getByRole("textbox", { name: "Worker labels" }), "broken");
    await userEvent.click(saveButton(c));
    expect(await within(c).findByText("Line 1 has no =. Write it as key=value.")).toBeInTheDocument();
    expect(within(c).queryByText("The atespace is empty.")).not.toBeInTheDocument();
  });

  it("keeps the form and what is typed when a read in the background fails, with the error above it", async () => {
    let reads = 0;
    fakeApi({ ...routes(), [`GET ${path}`]: () => (reads++ === 0 ? { body: substrateOff } : { status: 500, body: { error: "the read failed" } }) });
    const r = await openSettings();
    const c = await card();
    await userEvent.type(within(c).getByLabelText("Atespace"), "team-a");
    await r.client.invalidateQueries({ queryKey: keyOf });
    expect(await within(c).findByText("the read failed")).toBeInTheDocument();
    expect(within(c).getByLabelText("Atespace")).toHaveValue("team-a");
  });

  it("reads the card again when a save fails: the server may have stored it", async () => {
    const fake = fakeApi({ ...routes(), [`PUT ${path}`]: { status: 500, body: { error: "the save failed" } } });
    await openSettings();
    const c = await card();
    const before = gets(fake);
    await userEvent.click(saveButton(c));
    expect(await within(c).findByText("the save failed")).toBeInTheDocument();
    await vi.waitFor(() => expect(gets(fake)).toBe(before + 1));
  });

  it("puts the list of a refused save under its title", async () => {
    fakeApi({ ...routes(), [`PUT ${path}`]: { status: 400, body: { error: "Nothing was saved.", problems: ["The atespace is empty."] } } });
    await openSettings();
    const c = await card();
    await userEvent.click(saveButton(c));
    const list = await within(c).findByRole("list");
    expect(list.parentElement).toHaveTextContent("Nothing was saved.");
    expect(list.parentElement).not.toBe(within(c).getByRole("alert"));
  });

  it("takes a label named constructor as one label, not a double", async () => {
    const fake = fakeApi({ ...routes(), [`PUT ${path}`]: { body: substrateOff } });
    await openSettings();
    const c = await card();
    await userEvent.click(advanced(c));
    await userEvent.type(within(c).getByRole("textbox", { name: "Worker labels" }), "constructor=x");
    await userEvent.click(saveButton(c));
    await within(c).findByRole("status");
    expect(fake.find("PUT", path)[0].body).toMatchObject({ workerLabels: { constructor: "x" } });
  });

  it("puts the cursor in the labels field when its text has a problem", async () => {
    fakeApi(routes());
    await openSettings();
    const c = await card();
    await userEvent.click(advanced(c));
    const labels = within(c).getByRole("textbox", { name: "Worker labels" });
    await userEvent.type(labels, "broken");
    await userEvent.click(saveButton(c));
    await within(c).findByText(/^Line 1/);
    expect(labels).toHaveFocus();
  });

  it("opens the card at load when it is on and has problems, and lists them without an alert", async () => {
    fakeApi({ ...routes(), [`GET ${path}`]: { body: { ...substrateOff, enabled: true, problems: ["The cluster has no Substrate CA."] } } });
    renderApp("/admin/settings");
    await screen.findByRole("heading", { name: "Global settings", level: 1 });
    await waitFor(() => expect(screen.queryByText("Loading…")).not.toBeInTheDocument());
    const c = await screen.findByRole("region", { name: "Substrate" });
    expect(await within(c).findByText("The cluster has no Substrate CA.")).toBeVisible();
    expect(within(c).queryByRole("alert")).not.toBeInTheDocument();
  });

  it("stays folded at load when nothing is broken", async () => {
    fakeApi(routes());
    renderApp("/admin/settings");
    await screen.findByRole("heading", { name: "Global settings", level: 1 });
    await waitFor(() => expect(screen.queryByText("Loading…")).not.toBeInTheDocument());
    const c = await screen.findByRole("region", { name: "Substrate" });
    expect(within(c).getByLabelText("Atespace")).toBeInTheDocument();
    expect(within(c).getByRole("button", { name: "Substrate" })).toHaveAttribute("aria-expanded", "false");
  });

  it("keeps the saved values and the focus right after a save, also after the re-read", async () => {
    const stored = { ...substrateOff, atespace: "team-a" };
    let done = false;
    const fake = fakeApi({
      ...routes(),
      [`GET ${path}`]: () => ({ body: done ? stored : substrateOff }),
      [`PUT ${path}`]: () => {
        done = true;
        return { body: stored };
      },
    });
    await openSettings();
    const c = await card();
    const field = within(c).getByLabelText("Atespace");
    await userEvent.type(field, "team-a{enter}");
    await within(c).findByRole("status");
    expect(field).toHaveValue("team-a");
    expect(field).toHaveFocus();
    // The re-read comes with the stored values.
    await vi.waitFor(() => expect(gets(fake)).toBeGreaterThan(1));
    expect(field).toHaveValue("team-a");
  });

  it("keeps the saved values when the re-read after a save fails, and does not send the old ones again", async () => {
    let reads = 0;
    const fake = fakeApi({
      ...routes(),
      [`GET ${path}`]: () => (reads++ === 0 ? { body: substrateOff } : { status: 500, body: { error: "the read failed" } }),
      [`PUT ${path}`]: { body: { ...substrateOff, atespace: "team-a" } },
    });
    await openSettings();
    const c = await card();
    await userEvent.type(within(c).getByLabelText("Atespace"), "team-a");
    await userEvent.click(saveButton(c));
    expect(await within(c).findByText("the read failed")).toBeInTheDocument();
    expect(within(c).getByLabelText("Atespace")).toHaveValue("team-a");
    await userEvent.click(saveButton(c));
    await vi.waitFor(() => expect(fake.find("PUT", path)).toHaveLength(2));
    expect(fake.find("PUT", path)[1].body).toMatchObject({ atespace: "team-a" });
  });

  it("asks before turning it off when another tab turned it on under a form that started off", async () => {
    const fake = fakeApi({ ...routes(), [`PUT ${path}`]: { body: substrateOff } });
    const confirm = vi.spyOn(window, "confirm").mockReturnValue(false);
    const r = await openSettings();
    const c = await card();
    await userEvent.type(within(c).getByLabelText("Atespace"), "mine");
    r.client.setQueryData(keyOf, { ...substrateOff, enabled: true, atespace: "team-b" });
    await within(c).findByText(/changed while you were editing/);
    expect(within(c).getByRole("switch", { name: "Turn on Substrate" })).not.toBeChecked();
    await userEvent.click(saveButton(c));
    expect(confirm).toHaveBeenCalledTimes(1);
    expect(fake.find("PUT", path)).toHaveLength(0);
    // Cancel goes back to the stored value.
    expect(within(c).getByRole("switch", { name: "Turn on Substrate" })).toBeChecked();
  });

  it("opens the card when it is turned on and breaks later, and never closes it itself", async () => {
    fakeApi(routes());
    const r = await openSettings();
    const c = await card();
    const fold = within(c).getByRole("button", { name: "Substrate" });
    // The page starts with every card open: fold it.
    await userEvent.click(fold);
    expect(fold).toHaveAttribute("aria-expanded", "false");
    r.client.setQueryData(keyOf, { ...substrateOff, enabled: true, problems: ["The cluster has no Substrate CA."] });
    await vi.waitFor(() => expect(fold).toHaveAttribute("aria-expanded", "true"));
    // The admin closes it; the same problems read again do not open it.
    await userEvent.click(fold);
    r.client.setQueryData(keyOf, { ...substrateOff, enabled: true, problems: ["The cluster has no Substrate CA."], jobsNamespace: "x" });
    await new Promise((res) => setTimeout(res, 20));
    expect(fold).toHaveAttribute("aria-expanded", "false");
  });

  it("does not fold a card the admin opened when the first answer comes", async () => {
    let release: (v: unknown) => void = () => undefined;
    const held = new Promise((res) => (release = res));
    fakeApi({ ...routes(), [`GET ${path}`]: async () => ({ body: await held }) });
    renderApp("/admin/settings");
    await screen.findByRole("heading", { name: "Global settings", level: 1 });
    const c = await screen.findByRole("region", { name: "Substrate" });
    await userEvent.click(within(c).getByRole("button", { name: "Substrate" }));
    release(substrateOff);
    await within(c).findByLabelText("Atespace");
    expect(within(c).getByRole("button", { name: "Substrate" })).toHaveAttribute("aria-expanded", "true");
  });

  it("holds the text fields while a save runs, without taking the focus", async () => {
    let release: (v: unknown) => void = () => undefined;
    const held = new Promise((res) => (release = res));
    fakeApi({ ...routes(), [`PUT ${path}`]: async () => ({ body: await held }) });
    await openSettings();
    const c = await card();
    const field = within(c).getByLabelText("Atespace");
    await userEvent.type(field, "team-a{enter}");
    await vi.waitFor(() => expect(field).toHaveAttribute("readonly"));
    expect(field).toHaveFocus();
    release({ ...substrateOff, atespace: "team-a" });
    await within(c).findByRole("status");
    expect(field).not.toHaveAttribute("readonly");
  });

  it("tells the admin to set Run on for each repository", async () => {
    fakeApi(routes());
    await openSettings();
    const c = await card();
    expect(within(c).getByText(/Then set Run on to Substrate in the settings of each repository that should use it\. A run that has started finishes where it started\./)).toBeInTheDocument();
  });

  it("clears the old label errors when the saved values are taken", async () => {
    const r = (fakeApi(routes()), await openSettings());
    const c = await card();
    await userEvent.click(advanced(c));
    await userEvent.type(within(c).getByRole("textbox", { name: "Worker labels" }), "broken");
    await userEvent.click(saveButton(c));
    expect(await within(c).findByText(/^Line 1/)).toBeInTheDocument();
    r.client.setQueryData(keyOf, { ...substrateOff, atespace: "team-b" });
    await userEvent.click(await within(c).findByRole("button", { name: "Use the saved values" }));
    expect(within(c).getByLabelText("Atespace")).toHaveValue("team-b");
    expect(within(c).getByRole("textbox", { name: "Worker labels" })).toHaveValue("");
    expect(within(c).queryByText(/^Line 1/)).not.toBeInTheDocument();
  });

  it("clears the old refusal when the saved values are taken", async () => {
    fakeApi({ ...routes(), [`PUT ${path}`]: { status: 400, body: { error: "Nothing was saved.", problems: ["The atespace is empty."] } } });
    const r = await openSettings();
    const c = await card();
    await userEvent.type(within(c).getByLabelText("Atespace"), "mine");
    await userEvent.click(saveButton(c));
    expect(await within(c).findByText("The atespace is empty.")).toBeInTheDocument();
    r.client.setQueryData(keyOf, { ...substrateOff, atespace: "team-b" });
    await userEvent.click(await within(c).findByRole("button", { name: "Use the saved values" }));
    expect(within(c).queryByText("The atespace is empty.")).not.toBeInTheDocument();
  });

  it("shows no warning when the typed values are the stored ones, as after a save whose answer failed", async () => {
    let stored = false;
    fakeApi({
      ...routes(),
      [`GET ${path}`]: () => ({ body: stored ? { ...substrateOff, atespace: "team-a" } : substrateOff }),
      [`PUT ${path}`]: () => {
        stored = true;
        return { status: 502, body: { error: "bad gateway" } };
      },
    });
    await openSettings();
    const c = await card();
    await userEvent.type(within(c).getByLabelText("Atespace"), "team-a");
    await userEvent.click(saveButton(c));
    expect(await within(c).findByText("bad gateway")).toBeInTheDocument();
    await vi.waitFor(() => expect(within(c).getByLabelText("Atespace")).toHaveValue("team-a"));
    await new Promise((res) => setTimeout(res, 20));
    expect(within(c).queryByText(/changed while you were editing/)).not.toBeInTheDocument();
  });
});
