import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { ModelTestView } from "./api";
import { MeContext } from "./layout/me";
import { AddModelForm, EditModelForm, keyLine, parseTokens, windowText, type EditableModel } from "./ModelForms";
import { fakeApi } from "./test/fakeApi";
import { ssoAdmin } from "./test/fixtures";

describe("parseTokens", () => {
  it.each<[string, number | null | undefined]>([
    ["1,000,000", 1000000],
    [" 64 000 ", 64000],
    ["1_000", 1000],
    ["", null],
    ["  ", null],
    ["1M", undefined],
    ["1.5", undefined],
    ["-5", undefined],
  ])("reads %j as %j", (text, want) => {
    expect(parseTokens(text)).toBe(want);
  });
});

describe("windowText", () => {
  it.each<[number | null, number | null, string]>([
    [1_000_000, 64_000, "1M / 64k"],
    [200_000, null, "200k / –"],
    [null, 64_000, "– / 64k"],
    [null, null, ""],
  ])("shows %j and %j as %j", (contextWindow, maxOutput, want) => {
    expect(windowText(contextWindow, maxOutput)).toBe(want);
  });
});

const reply: ModelTestView = { ok: true, status: 200, ms: 1180, body: "", reason: "" };
const opus: EditableModel = {
  id: "m-opus",
  name: "Claude Opus",
  baseURL: "https://llm.example.com/v1",
  contextWindow: null,
  maxOutput: null,
  compaction: false,
  key: { set: true, updatedAt: "2026-12-01T00:00:00Z" },
  noKey: false,
};

function renderForm(ui: React.ReactNode) {
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  const r = render(
    <QueryClientProvider client={client}>
      <MeContext.Provider value={ssoAdmin}>{ui}</MeContext.Provider>
    </QueryClientProvider>,
  );
  return { ...r, client };
}

// holds lists the mutations still in the cache whose variables hold text.
const holds = (client: QueryClient, text: string) =>
  client
    .getMutationCache()
    .getAll()
    .filter((m) => JSON.stringify(m.state.variables ?? null).includes(text));

const resultNote = "Sent from the pergent.sh server.";

describe("EditModelForm Test", () => {
  afterEach(() => vi.unstubAllGlobals());
  const routes = { "POST /api/admin/models/test": { body: reply }, "PUT /api/admin/models/m-opus": { body: {} } };
  const edit = () =>
    renderForm(
      <EditModelForm m={opus} path="/api/admin/models/m-opus" testPath="/api/admin/models/test" windowOff="" compactionOff="" onDone={() => {}} onSaved={() => {}} />,
    );
  const form = () => screen.getByRole("form", { name: "Edit Claude Opus" });

  it("puts Test on the left of the buttons, Cancel and Save on the right", () => {
    fakeApi(routes);
    edit();
    const buttons = within(form()).getAllByRole("button").map((b) => b.textContent);
    expect(buttons.slice(-3)).toEqual(["Test", "Cancel", "Save"]);
  });

  it("tests the stored key with the entry's id and the base URL, and sends no key", async () => {
    const fake = fakeApi(routes);
    edit();
    await userEvent.click(within(form()).getByRole("button", { name: "Test" }));
    expect(await within(form()).findByRole("status")).toHaveTextContent("Passed · 200 · 1.2 s");
    expect(fake.find("POST", "/api/admin/models/test").map((c) => c.body)).toEqual([{ id: "m-opus", baseURL: "https://llm.example.com/v1" }]);
  });

  it("counts a trailing / or spaces as the same base URL", async () => {
    const fake = fakeApi(routes);
    edit();
    const url = within(form()).getByLabelText("Base URL");
    await userEvent.type(url, "/ ");
    await userEvent.click(within(form()).getByRole("button", { name: "Test" }));
    await within(form()).findByRole("status");
    expect(fake.find("POST", "/api/admin/models/test")[0].body).toEqual({ id: "m-opus", baseURL: "https://llm.example.com/v1/" });
  });

  it("asks for the key again before it tests a new base URL, and sends nothing", async () => {
    const fake = fakeApi(routes);
    edit();
    const url = within(form()).getByLabelText("Base URL");
    await userEvent.clear(url);
    await userEvent.type(url, "https://other.example.com/v1");
    expect(within(form()).queryByLabelText("New API key")).not.toBeInTheDocument();
    await userEvent.click(within(form()).getByRole("button", { name: "Test" }));
    expect(await within(form()).findByText("Type the key again to test with a new base URL.")).toBeInTheDocument();
    expect(within(form()).getByLabelText("New API key")).toHaveValue("");
    // The cursor waits in the key's input.
    expect(within(form()).getByLabelText("New API key")).toHaveFocus();
    expect(fake.calls).toHaveLength(0);
    // The text goes with the first letter of the key; with the key typed, the test sends it.
    await userEvent.keyboard("s");
    expect(within(form()).queryByText("Type the key again to test with a new base URL.")).not.toBeInTheDocument();
    await userEvent.keyboard("k-new");
    await userEvent.click(within(form()).getByRole("button", { name: "Test" }));
    expect(await within(form()).findByRole("status")).toHaveTextContent("Passed");
    expect(fake.find("POST", "/api/admin/models/test")[0].body).toEqual({ id: "m-opus", baseURL: "https://other.example.com/v1", apiKey: "sk-new" });
    expect(document.body.textContent).not.toContain("sk-new");
  });

  it("asks for the key again before it saves a new base URL, and puts nothing", async () => {
    const fake = fakeApi(routes);
    edit();
    const url = within(form()).getByLabelText("Base URL");
    await userEvent.clear(url);
    await userEvent.type(url, "https://other.example.com/v1");
    await userEvent.click(within(form()).getByRole("button", { name: "Save" }));
    expect(await within(form()).findByText("Type the key again to use a new base URL.")).toBeInTheDocument();
    expect(within(form()).getByLabelText("New API key")).toHaveFocus();
    expect(fake.calls).toHaveLength(0);
    await userEvent.keyboard("s");
    expect(within(form()).queryByText("Type the key again to use a new base URL.")).not.toBeInTheDocument();
    await userEvent.keyboard("k-new");
    await userEvent.click(within(form()).getByRole("button", { name: "Save" }));
    await vi.waitFor(() => expect(fake.find("PUT", "/api/admin/models/m-opus")).toHaveLength(1));
    expect(fake.find("PUT", "/api/admin/models/m-opus")[0].body).toEqual({ name: "Claude Opus", baseURL: "https://other.example.com/v1", apiKey: "sk-new" });
  });

  it("says a new base URL needs the key typed again, in the key's hint", async () => {
    fakeApi(routes);
    edit();
    expect(form()).not.toHaveTextContent("a new base URL needs the key");
    await userEvent.type(within(form()).getByLabelText("Base URL"), "2");
    expect(form()).toHaveTextContent("Set · a new base URL needs the key typed again");
    // Back to the stored one, with a trailing /: the usual hint.
    await userEvent.clear(within(form()).getByLabelText("Base URL"));
    await userEvent.type(within(form()).getByLabelText("Base URL"), "https://llm.example.com/v1/");
    expect(form()).not.toHaveTextContent("a new base URL needs the key");
  });

  it("drops that hint once a key is typed, and brings it back when the key is cleared", async () => {
    fakeApi(routes);
    edit();
    await userEvent.type(within(form()).getByLabelText("Base URL"), "2");
    await userEvent.click(within(form()).getByRole("button", { name: "Test" }));
    await userEvent.keyboard("sk-new");
    expect(form()).not.toHaveTextContent("a new base URL needs the key");
    await userEvent.clear(within(form()).getByLabelText("New API key"));
    expect(form()).toHaveTextContent("Set · a new base URL needs the key typed again");
  });

  it("drops a result when the base URL changes: it was for the old one", async () => {
    fakeApi(routes);
    edit();
    await userEvent.click(within(form()).getByRole("button", { name: "Test" }));
    expect(await within(form()).findByRole("status")).toHaveTextContent("Passed");
    await userEvent.type(within(form()).getByLabelText("Base URL"), "2");
    expect(within(form()).queryByRole("status")).not.toBeInTheDocument();
    expect(form()).not.toHaveTextContent(resultNote);
  });

  it("puts the cursor in the key's input when Replace opens it", async () => {
    fakeApi(routes);
    edit();
    await userEvent.click(within(form()).getByRole("button", { name: "Replace" }));
    expect(within(form()).getByLabelText("New API key")).toHaveFocus();
  });

  it("counts an emptied base URL as a new one too", async () => {
    const fake = fakeApi(routes);
    edit();
    await userEvent.clear(within(form()).getByLabelText("Base URL"));
    await userEvent.click(within(form()).getByRole("button", { name: "Test" }));
    expect(await within(form()).findByText("Type the key again to test with a new base URL.")).toBeInTheDocument();
    expect(fake.calls).toHaveLength(0);
  });

  it("tests a replacement key at the stored base URL", async () => {
    const fake = fakeApi(routes);
    edit();
    await userEvent.click(within(form()).getByRole("button", { name: "Replace" }));
    await userEvent.type(within(form()).getByLabelText("New API key"), "sk-rotated");
    await userEvent.click(within(form()).getByRole("button", { name: "Test" }));
    await within(form()).findByRole("status");
    expect(fake.find("POST", "/api/admin/models/test")[0].body).toEqual({ id: "m-opus", baseURL: "https://llm.example.com/v1", apiKey: "sk-rotated" });
  });
});

describe("AddModelForm Test", () => {
  afterEach(() => vi.unstubAllGlobals());
  const add = () =>
    renderForm(<AddModelForm path="/api/teams/2/models" testPath="/api/teams/2/models/test" windowOff="" compactionOff="" onAdded={() => {}} onCancel={() => {}} />);
  const form = () => screen.getByRole("form", { name: "Add a model" });

  it("puts Test on the left of the buttons, Cancel and Add model on the right", () => {
    fakeApi({});
    add();
    const buttons = within(form()).getAllByRole("button").map((b) => b.textContent);
    expect(buttons.slice(-3)).toEqual(["Test", "Cancel", "Add model"]);
  });

  it("tests the provider, model, base URL and key typed, and adds nothing", async () => {
    const fake = fakeApi({ "POST /api/teams/2/models/test": { body: { ...reply, status: 401, ok: false, ms: 310 } } });
    add();
    await userEvent.type(within(form()).getByLabelText("Name"), "Fast");
    await userEvent.selectOptions(within(form()).getByLabelText("Provider"), "openai");
    await userEvent.type(within(form()).getByLabelText("Model"), " fast-model ");
    await userEvent.type(within(form()).getByLabelText("Base URL"), "https://llm.example.com/v1 ");
    await userEvent.type(within(form()).getByLabelText("API key"), "sk-typed");
    await userEvent.click(within(form()).getByRole("button", { name: "Test" }));
    expect(await within(form()).findByRole("status")).toHaveTextContent("Key rejected · 401 · 0.3 s");
    expect(fake.calls.map((c) => [c.method, c.url, c.body])).toEqual([
      ["POST", "/api/teams/2/models/test", { provider: "openai", model: "fast-model", baseURL: "https://llm.example.com/v1", apiKey: "sk-typed" }],
    ]);
    // The key stays in its input for Add model.
    expect(within(form()).getByLabelText("API key")).toHaveValue("sk-typed");
  });

  it("asks for the key and sends nothing when none is typed", async () => {
    const fake = fakeApi({});
    add();
    await userEvent.selectOptions(within(form()).getByLabelText("Provider"), "openai");
    await userEvent.type(within(form()).getByLabelText("Model"), "fast-model");
    await userEvent.click(within(form()).getByRole("button", { name: "Test" }));
    expect(await within(form()).findByText("Type the API key to test.")).toBeInTheDocument();
    expect(fake.calls).toHaveLength(0);
    await userEvent.type(within(form()).getByLabelText("API key"), "s");
    expect(within(form()).queryByText("Type the API key to test.")).not.toBeInTheDocument();
  });

  it.each<[string, (f: HTMLElement) => Promise<void>]>([
    ["the provider", (f) => userEvent.selectOptions(within(f).getByLabelText("Provider"), "groq")],
    ["the model", (f) => userEvent.type(within(f).getByLabelText("Model"), "-2")],
    ["the base URL", (f) => userEvent.type(within(f).getByLabelText("Base URL"), "https://llm.example.com/v2")],
  ])("drops a result when %s changes: it was for the old values", async (_, change) => {
    fakeApi({ "POST /api/teams/2/models/test": { body: reply } });
    add();
    await userEvent.selectOptions(within(form()).getByLabelText("Provider"), "openai");
    await userEvent.type(within(form()).getByLabelText("Model"), "fast-model");
    await userEvent.type(within(form()).getByLabelText("API key"), "sk-typed");
    await userEvent.click(within(form()).getByRole("button", { name: "Test" }));
    expect(await within(form()).findByRole("status")).toHaveTextContent("Passed");
    await change(form());
    expect(within(form()).queryByRole("status")).not.toBeInTheDocument();
    expect(form()).not.toHaveTextContent(resultNote);
  });

  it("drops a result when the other provider's ID changes", async () => {
    fakeApi({ "POST /api/teams/2/models/test": { body: reply } });
    add();
    await userEvent.selectOptions(within(form()).getByLabelText("Provider"), "other");
    await userEvent.type(within(form()).getByLabelText("Provider ID"), "gateway");
    await userEvent.type(within(form()).getByLabelText("Model"), "fast-model");
    await userEvent.type(within(form()).getByLabelText("Base URL"), "https://llm.example.com/v1");
    await userEvent.type(within(form()).getByLabelText("API key"), "sk-typed");
    await userEvent.click(within(form()).getByRole("button", { name: "Test" }));
    expect(await within(form()).findByRole("status")).toHaveTextContent("Passed");
    await userEvent.type(within(form()).getByLabelText("Provider ID"), "-2");
    expect(within(form()).queryByRole("status")).not.toBeInTheDocument();
  });

  it("drops the test's result and its key after an add", async () => {
    const fake = fakeApi({
      "POST /api/teams/2/models/test": { body: reply },
      "POST /api/teams/2/models": { status: 201, body: { name: "Fast" } },
    });
    const { client } = add();
    await userEvent.type(within(form()).getByLabelText("Name"), "Fast");
    await userEvent.selectOptions(within(form()).getByLabelText("Provider"), "openai");
    await userEvent.type(within(form()).getByLabelText("Model"), "fast-model");
    await userEvent.type(within(form()).getByLabelText("API key"), "sk-typed");
    await userEvent.click(within(form()).getByRole("button", { name: "Test" }));
    expect(await within(form()).findByText(/Passed/)).toBeInTheDocument();
    await userEvent.click(within(form()).getByRole("button", { name: "Add model" }));
    expect(await within(form()).findByText("Added Fast.")).toBeInTheDocument();
    expect(fake.find("POST", "/api/teams/2/models")).toHaveLength(1);
    expect(within(form()).queryByText(/Passed/)).not.toBeInTheDocument();
    expect(form()).not.toHaveTextContent(resultNote);
    // No mutation holds the key once the add is done.
    await vi.waitFor(() => expect(holds(client, "sk-typed")).toHaveLength(0));
  });
});

describe("keyLine", () => {
  it("says No key for an entry that needs no key, else the key state", () => {
    expect(keyLine({ key: { set: false, updatedAt: null }, noKey: true })).toBe("No key");
    expect(keyLine({ key: { set: false, updatedAt: null }, noKey: false })).toBe("Key not set");
  });
});

describe("a model with no API key", () => {
  afterEach(() => vi.unstubAllGlobals());
  const noKeyBox = (f: HTMLElement) => within(f).getByLabelText("This model needs no API key");

  describe("AddModelForm", () => {
    const add = () =>
      renderForm(<AddModelForm path="/api/teams/2/models" testPath="/api/teams/2/models/test" windowOff="" compactionOff="" onAdded={() => {}} onCancel={() => {}} />);
    const form = () => screen.getByRole("form", { name: "Add a model" });
    const fill = async (f: HTMLElement) => {
      await userEvent.type(within(f).getByLabelText("Name"), "Local");
      await userEvent.selectOptions(within(f).getByLabelText("Provider"), "openai");
      await userEvent.type(within(f).getByLabelText("Model"), "llama");
    };

    it("hides the key, needs a base URL, and sends noKey in place of a key", async () => {
      const fake = fakeApi({
        "POST /api/teams/2/models/test": { body: reply },
        "POST /api/teams/2/models": { status: 201, body: { name: "Local" } },
      });
      add();
      await fill(form());
      await userEvent.type(within(form()).getByLabelText("API key"), "sk-typed");
      await userEvent.click(noKeyBox(form()));
      expect(within(form()).queryByLabelText("API key")).not.toBeInTheDocument();
      expect(within(form()).getByLabelText("Base URL")).toBeRequired();
      expect(form()).toHaveTextContent("Required for a model with no API key");

      await userEvent.click(within(form()).getByRole("button", { name: "Test" }));
      expect(await within(form()).findByText("A model with no API key needs a base URL.")).toBeInTheDocument();
      expect(fake.calls).toHaveLength(0);

      await userEvent.type(within(form()).getByLabelText("Base URL"), "http://llm.example.com/v1");
      await userEvent.click(within(form()).getByRole("button", { name: "Test" }));
      expect(await within(form()).findByRole("status")).toHaveTextContent("Passed");
      await userEvent.click(within(form()).getByRole("button", { name: "Add model" }));
      expect(await within(form()).findByText("Added Local.")).toBeInTheDocument();
      expect(fake.calls.map((c) => c.body)).toEqual([
        { provider: "openai", model: "llama", baseURL: "http://llm.example.com/v1", noKey: true },
        { name: "Local", provider: "openai", model: "llama", baseURL: "http://llm.example.com/v1", noKey: true },
      ]);
      // The key typed before the tick is never sent.
      expect(JSON.stringify(fake.calls)).not.toContain("sk-typed");
    });

    it("brings the key back when the box is cleared", async () => {
      fakeApi({});
      add();
      await userEvent.click(noKeyBox(form()));
      await userEvent.click(noKeyBox(form()));
      expect(within(form()).getByLabelText("API key")).toBeRequired();
      expect(within(form()).getByLabelText("Base URL")).not.toBeRequired();
    });
  });

  describe("EditModelForm", () => {
    const routes = { "POST /api/admin/models/test": { body: reply }, "PUT /api/admin/models/m-local": { body: {} } };
    const local: EditableModel = { ...opus, id: "m-local", name: "Local", key: { set: false, updatedAt: null }, noKey: true };
    const edit = (m: EditableModel) =>
      renderForm(
        <EditModelForm m={m} path={`/api/admin/models/${m.id}`} testPath="/api/admin/models/test" windowOff="" compactionOff="" onDone={() => {}} onSaved={() => {}} />,
      );
    const form = (name: string) => screen.getByRole("form", { name: `Edit ${name}` });

    it("opens ticked for an entry with no key, tests with noKey, and saves a new base URL with no key typed", async () => {
      const fake = fakeApi(routes);
      edit(local);
      const f = form("Local");
      expect(noKeyBox(f)).toBeChecked();
      expect(within(f).queryByLabelText("New API key")).not.toBeInTheDocument();
      await userEvent.clear(within(f).getByLabelText("Base URL"));
      await userEvent.type(within(f).getByLabelText("Base URL"), "http://other.example.com/v1");
      await userEvent.click(within(f).getByRole("button", { name: "Test" }));
      expect(await within(f).findByRole("status")).toHaveTextContent("Passed");
      await userEvent.click(within(f).getByRole("button", { name: "Save" }));
      await vi.waitFor(() => expect(fake.find("PUT", "/api/admin/models/m-local")).toHaveLength(1));
      expect(fake.find("POST", "/api/admin/models/test")[0].body).toEqual({ id: "m-local", baseURL: "http://other.example.com/v1", noKey: true });
      // noKey is sent only when it changed.
      expect(fake.find("PUT", "/api/admin/models/m-local")[0].body).toEqual({ name: "Local", baseURL: "http://other.example.com/v1" });
    });

    it("asks for a key when the box is cleared, then saves it", async () => {
      const fake = fakeApi(routes);
      edit(local);
      const f = form("Local");
      await userEvent.click(noKeyBox(f));
      await userEvent.click(within(f).getByRole("button", { name: "Save" }));
      expect(await within(f).findByText("Type the API key, or tick This model needs no API key.")).toBeInTheDocument();
      expect(fake.calls).toHaveLength(0);
      await userEvent.type(within(f).getByLabelText("New API key"), "sk-new");
      await userEvent.click(within(f).getByRole("button", { name: "Save" }));
      await vi.waitFor(() => expect(fake.find("PUT", "/api/admin/models/m-local")).toHaveLength(1));
      expect(fake.find("PUT", "/api/admin/models/m-local")[0].body).toEqual({ name: "Local", baseURL: "https://llm.example.com/v1", apiKey: "sk-new" });
    });

    it("ticked on an entry with a key, says the key goes and sends noKey", async () => {
      const fake = fakeApi(routes);
      edit(opus);
      const f = form("Claude Opus");
      expect(noKeyBox(f)).not.toBeChecked();
      await userEvent.click(noKeyBox(f));
      expect(f).toHaveTextContent("Saving deletes the stored key.");
      expect(within(f).queryByRole("button", { name: "Replace" })).not.toBeInTheDocument();
      await userEvent.click(within(f).getByRole("button", { name: "Save" }));
      await vi.waitFor(() => expect(fake.find("PUT", "/api/admin/models/m-opus")).toHaveLength(1));
      expect(fake.find("PUT", "/api/admin/models/m-opus")[0].body).toEqual({ name: "Claude Opus", baseURL: "https://llm.example.com/v1", noKey: true });
    });
  });
});

describe("compaction", () => {
  afterEach(() => vi.unstubAllGlobals());
  const help =
    "The model writes a summary and continues, instead of failing. Turn this on for a model with a small context window. If opencode does not know this model, also set Context window and Max output.";
  const off = "Jobs do not compact for now: no pergent image supports this yet.";
  const box = (f: HTMLElement) => within(f).getByRole("checkbox", { name: "Compact when the context is full" });
  const add = (compactionOff = "") =>
    renderForm(
      <AddModelForm path="/api/teams/2/models" testPath="/api/teams/2/models/test" windowOff="" compactionOff={compactionOff} onAdded={() => {}} onCancel={() => {}} />,
    );
  const edit = (m: EditableModel, compactionOff = "") =>
    renderForm(
      <EditModelForm m={m} path="/api/admin/models/m-opus" testPath="/api/admin/models/test" windowOff="" compactionOff={compactionOff} onDone={() => {}} onSaved={() => {}} />,
    );
  const addForm = () => screen.getByRole("form", { name: "Add a model" });
  const editForm = () => screen.getByRole("form", { name: "Edit Claude Opus" });

  it.each([
    ["sends nothing when the box is not ticked", false],
    ["sends true when it is ticked, and unticks after the add", true],
  ])("add form: %s", async (_, tick) => {
    const fake = fakeApi({ "POST /api/teams/2/models": { status: 201, body: { name: "Local" } } });
    add();
    const f = addForm();
    expect(box(f)).not.toBeChecked();
    await userEvent.type(within(f).getByLabelText("Name"), "Local");
    await userEvent.selectOptions(within(f).getByLabelText("Provider"), "openai");
    await userEvent.type(within(f).getByLabelText("Model"), "llama");
    await userEvent.type(within(f).getByLabelText("API key"), "sk-k");
    if (tick) {
      // The label is part of the box: a click on the text ticks it.
      await userEvent.click(within(f).getByText("Compact when the context is full"));
      expect(box(f)).toBeChecked();
    }
    await userEvent.click(within(f).getByRole("button", { name: "Add model" }));
    expect(await within(f).findByText("Added Local.")).toBeInTheDocument();
    expect(fake.find("POST", "/api/teams/2/models")[0].body).toEqual({
      name: "Local",
      provider: "openai",
      model: "llama",
      baseURL: "",
      apiKey: "sk-k",
      ...(tick ? { compaction: true } : {}),
    });
    expect(box(f)).not.toBeChecked();
  });

  it.each([
    ["sends nothing when the box is not touched", false, 0, {}],
    ["sends true when it is ticked, with empty size fields", false, 1, { compaction: true }],
    ["sends false when it is unticked", true, 1, { compaction: false }],
    ["sends nothing when it is clicked twice", true, 2, {}],
  ])("edit form: %s", async (_, stored, clicks, sent) => {
    const fake = fakeApi({ "PUT /api/admin/models/m-opus": { body: {} } });
    edit({ ...opus, compaction: stored });
    const f = editForm();
    expect((box(f) as HTMLInputElement).checked).toBe(stored);
    for (let i = 0; i < clicks; i++) await userEvent.click(box(f));
    await userEvent.click(within(f).getByRole("button", { name: "Save" }));
    await vi.waitFor(() => expect(fake.find("PUT", "/api/admin/models/m-opus")).toHaveLength(1));
    expect(fake.find("PUT", "/api/admin/models/m-opus")[0].body).toEqual({ name: "Claude Opus", baseURL: "https://llm.example.com/v1", ...sent });
  });

  it("shows the exact help under the box, and no other line when Jobs compact", () => {
    edit(opus);
    const f = editForm();
    expect(within(f).getByText(help)).toBeInTheDocument();
    expect(box(f)).toHaveAccessibleDescription(help);
  });

  it.each([
    ["add", () => add(off), addForm],
    ["edit", () => edit(opus, off), editForm],
  ])("%s form: says why Jobs do not compact, as a problem only while ticked", async (_, render, form) => {
    render();
    const f = form();
    const line = within(f).getByText(off);
    expect(box(f)).toHaveAccessibleDescription(`${help} ${off}`);
    expect(line).not.toHaveClass("problem");
    await userEvent.click(box(f));
    expect(line).toHaveClass("problem", "text-bad");
  });
});
