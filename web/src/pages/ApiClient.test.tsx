import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";

import { fakeApi } from "../test/fakeApi";
import {
  apiClientFastgateway,
  apiKeyFresh,
  apiReviewRowDone,
  apiReviewRowQueued,
  apiReviewRows,
  librarySkills,
  models,
  operator,
  viewer,
} from "../test/fixtures";
import { renderApp } from "../test/render";

afterEach(() => vi.unstubAllGlobals());

const url = "/api/admin/api-clients/fastgateway";
const base = {
  "GET /api/me": { body: operator },
  "GET /api/skills": { body: librarySkills },
  "GET /api/admin/models": { body: models },
  [`GET ${url}`]: { body: apiClientFastgateway },
};

describe("API client: Run on", () => {
  const openSettings = async () => {
    const r = renderApp("/api-clients/fastgateway");
    await userEvent.click(await screen.findByRole("tab", { name: "Settings" }));
    return r;
  };
  const saved = (fake: ReturnType<typeof fakeApi>) => fake.find("PUT", url)[0].body as { runBackend?: unknown };
  const clientWith = (runBackend: string, substrateAvailable: boolean) => ({ ...apiClientFastgateway, runBackend, substrateAvailable });
  const routesFor = (client: object) => ({ ...base, [`GET ${url}`]: { body: client }, [`PUT ${url}`]: { body: client } });

  it("offers Jobs and Substrate while the switch is on, and sends the pick", async () => {
    const fake = fakeApi(routesFor(clientWith("kubernetes", true)));
    await openSettings();
    const run = await screen.findByLabelText("Run on");
    expect(run).toHaveValue("kubernetes");
    expect(within(run).getAllByRole("option").map((o) => o.textContent)).toEqual(["Jobs", "Substrate"]);
    await userEvent.selectOptions(run, "substrate");
    await userEvent.click(screen.getByRole("button", { name: "Save settings" }));
    expect(saved(fake).runBackend).toBe("substrate");
  });

  it("never reads the Substrate card: the client view has the switch", async () => {
    const fake = fakeApi(routesFor(clientWith("kubernetes", true)));
    await openSettings();
    await screen.findByLabelText("Run on");
    expect(fake.find("GET", "/api/admin/substrate")).toHaveLength(0);
  });

  it("hides the select while the switch is off, and still sends Jobs", async () => {
    const fake = fakeApi(routesFor(clientWith("kubernetes", false)));
    await openSettings();
    await screen.findByLabelText("Callback URL");
    expect(screen.queryByLabelText("Run on")).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Save settings" }));
    expect(saved(fake).runBackend).toBe("kubernetes");
  });

  it("keeps Substrate in the body when the switch is off and the client has it, and ties the hint to the select", async () => {
    const fake = fakeApi(routesFor(clientWith("substrate", false)));
    await openSettings();
    const run = await screen.findByLabelText("Run on");
    expect(run).toBeDisabled();
    expect(run).toHaveDisplayValue("Substrate (turned off by an admin)");
    expect(run).toHaveAccessibleDescription(/until an admin turns Substrate on again/);
    await userEvent.click(screen.getByRole("button", { name: "Save settings" }));
    expect(saved(fake).runBackend).toBe("substrate");
  });

  it("sends what the client has now, not what it had when the form opened, when the person picked nothing", async () => {
    const fake = fakeApi(routesFor(clientWith("kubernetes", true)));
    const r = await openSettings();
    await screen.findByLabelText("Run on");
    // Another admin moved the client to Substrate while this form was open.
    r.client.setQueryData(["api-client", "fastgateway"], clientWith("substrate", true));
    await vi.waitFor(() => expect(screen.getByLabelText("Run on")).toHaveValue("substrate"));
    await userEvent.click(screen.getByRole("button", { name: "Save settings" }));
    expect(saved(fake).runBackend).toBe("substrate");
  });

  it("keeps working from the person's pick after the stored backend really changes under the form", async () => {
    const fake = fakeApi(routesFor(clientWith("kubernetes", true)));
    const r = await openSettings();
    await userEvent.selectOptions(await screen.findByLabelText("Run on"), "substrate");
    r.client.setQueryData(["api-client", "fastgateway"], clientWith("substrate", true));
    await userEvent.selectOptions(screen.getByLabelText("Run on"), "kubernetes");
    await userEvent.click(screen.getByRole("button", { name: "Save settings" }));
    expect(saved(fake).runBackend).toBe("kubernetes");
  });

  it("forgets the pick once it is saved, so a later save does not move the client back", async () => {
    const fake = fakeApi({
      ...base,
      [`GET ${url}`]: { body: clientWith("substrate", true) },
      [`PUT ${url}`]: (call) => ({ body: { ...clientWith("substrate", true), runBackend: (call.body as { runBackend: string }).runBackend } }),
    });
    const r = await openSettings();
    await userEvent.selectOptions(await screen.findByLabelText("Run on"), "kubernetes");
    await userEvent.click(screen.getByRole("button", { name: "Save settings" }));
    expect(await screen.findByText("Settings saved.")).toBeInTheDocument();
    // Another admin sets Substrate again; this person saves something else.
    r.client.setQueryData(["api-client", "fastgateway"], clientWith("substrate", true));
    await vi.waitFor(() => expect(screen.getByLabelText("Run on")).toHaveValue("substrate"));
    await userEvent.type(screen.getByLabelText("Callback URL"), "x");
    await userEvent.click(screen.getByRole("button", { name: "Save settings" }));
    await vi.waitFor(() => expect(fake.find("PUT", url)).toHaveLength(2));
    expect((fake.find("PUT", url)[1].body as { runBackend: string }).runBackend).toBe("substrate");
  });

  it("lets the person go back to Jobs from an unsaved Substrate pick when an admin turns the switch off", async () => {
    const fake = fakeApi(routesFor(clientWith("kubernetes", true)));
    const r = await openSettings();
    await userEvent.selectOptions(await screen.findByLabelText("Run on"), "substrate");
    r.client.setQueryData(["api-client", "fastgateway"], clientWith("kubernetes", false));
    const run = await screen.findByLabelText("Run on");
    await vi.waitFor(() => expect(run).toBeEnabled());
    expect(run).toHaveValue("substrate");
    await userEvent.selectOptions(run, "kubernetes");
    await userEvent.click(screen.getByRole("button", { name: "Save settings" }));
    expect(saved(fake).runBackend).toBe("kubernetes");
  });
});

describe("API client: settings", () => {
  const testBox = () => screen.findByRole("region", { name: "Test callback" });
  const openSettings = async () => {
    renderApp("/api-clients/fastgateway");
    await userEvent.click(await screen.findByRole("tab", { name: "Settings" }));
  };

  it("opens on the reviews, with the settings a tab away, filled from the client", async () => {
    fakeApi(base);
    renderApp("/api-clients/fastgateway");
    expect(await screen.findByRole("heading", { name: "fastgateway" })).toBeInTheDocument();
    expect(screen.getAllByRole("tab").map((t) => t.textContent)).toEqual(["Reviews", "Settings", "Keys"]);
    expect(screen.getByRole("tab", { name: "Reviews" })).toHaveAttribute("aria-selected", "true");
    await userEvent.click(screen.getByRole("tab", { name: "Settings" }));
    expect(screen.getByRole("tab", { name: "Settings" })).toHaveAttribute("aria-selected", "true");
    expect(await screen.findByRole("switch", { name: "Skill code-review" })).toBeChecked();
    expect(screen.getByRole("switch", { name: "Skill security-review" })).not.toBeChecked();
    expect(screen.getByLabelText("Model")).toHaveValue("");
    expect(screen.getByLabelText("Callback URL")).toHaveValue("https://fastgateway.example.com/hooks/pergent");
    expect(screen.getByLabelText("Max request bytes")).toHaveValue(524288);
    expect(screen.getByLabelText("Monthly token budget")).toHaveValue(10_000_000);
    expect(screen.getByText(/Tokens per calendar month \(UTC\): input, cache read, cache write, output and reasoning\. A request over it is refused\./)).toBeInTheDocument();
  });

  it("saves the settings with exactly {skills, modelId, callbackUrl, limits}", async () => {
    const fake = fakeApi({ ...base, [`PUT ${url}`]: { body: apiClientFastgateway } });
    await openSettings();
    await userEvent.click(await screen.findByRole("switch", { name: "Skill security-review" }));
    await userEvent.selectOptions(screen.getByLabelText("Model"), "m-opus");
    const urlField = screen.getByLabelText("Callback URL");
    await userEvent.clear(urlField);
    await userEvent.type(urlField, "https://example.com/cb");
    const files = screen.getByLabelText("Max files");
    await userEvent.clear(files);
    await userEvent.type(files, "300");
    await userEvent.click(screen.getByRole("button", { name: "Save settings" }));

    const [put] = fake.find("PUT", url);
    expect(put.body).toEqual({
      skills: ["code-review", "security-review"],
      modelId: "m-opus",
      callbackUrl: "https://example.com/cb",
      limits: { maxRequestBytes: 524288, maxFiles: 300, maxInFlight: 5, requestsPerHour: 600, monthlyTokenBudget: 10_000_000 },
      runBackend: "kubernetes",
    });
    expect(put.headers.get("X-CSRF-Token")).toBe("csrf-123");
    expect(await screen.findByText("Settings saved.")).toBeInTheDocument();
  });

  it("keeps a skill the library no longer has, and says so", async () => {
    const fake = fakeApi({
      ...base,
      [`GET ${url}`]: { body: { ...apiClientFastgateway, skills: ["code-review", "retired"] } },
      [`PUT ${url}`]: { body: apiClientFastgateway },
    });
    await openSettings();
    const gone = await screen.findByRole("switch", { name: "Skill retired" });
    expect(gone).toBeChecked();
    expect(gone.closest(".skill")).toHaveTextContent("not in the library");
    await userEvent.click(screen.getByRole("button", { name: "Save settings" }));
    await screen.findByText("Settings saved.");
    expect((fake.find("PUT", url)[0].body as { skills: string[] }).skills).toEqual(["code-review", "retired"]);
  });

  it("shows the server's text when the settings are refused", async () => {
    fakeApi({ ...base, [`PUT ${url}`]: { status: 400, body: { error: "max files must be from 1 to 1000" } } });
    await openSettings();
    await userEvent.click(await screen.findByRole("button", { name: "Save settings" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("max files must be from 1 to 1000");
  });

  it("gives a user the not-found page and calls no admin route", async () => {
    const fake = fakeApi({ "GET /api/me": { body: viewer } });
    renderApp("/api-clients/fastgateway");
    expect(await screen.findByRole("heading", { name: "Not found" })).toBeInTheDocument();
    expect(fake.calls.filter((c) => c.url.startsWith("/api/admin/"))).toEqual([]);
  });

  it("gives the not-found page for a client that is not there", async () => {
    fakeApi({ ...base, [`GET ${url}`]: { status: 404, body: { error: "not found" } } });
    renderApp("/api-clients/fastgateway");
    expect(await screen.findByRole("heading", { name: "Not found" })).toBeInTheDocument();
  });

  it("rotates the callback secret, shows the new one once and says the old one still works", async () => {
    vi.stubGlobal("confirm", vi.fn(() => true));
    const fake = fakeApi({
      ...base,
      [`POST ${url}/secret`]: { body: { callbackSecret: "whsec_rotated" } },
      // Once rotated, the client says until when the old one signs.
      [`GET ${url}`]: (() => {
        let n = 0;
        return () => ({
          body: n++ === 0 ? apiClientFastgateway : { ...apiClientFastgateway, previousSecretUntil: "2026-11-12T10:00:00Z" },
        });
      })(),
    });
    await openSettings();
    await userEvent.click(await screen.findByRole("button", { name: "Rotate secret" }));
    expect(fake.find("POST", `${url}/secret`)).toHaveLength(1);
    const box = await screen.findByRole("region", { name: "New callback secret" });
    expect(box).toHaveTextContent("whsec_rotated");
    expect(box).toHaveTextContent("Copy this secret now: it is not shown again.");
    expect(await screen.findByText("The old secret also works until 2026-11-12 10:00 UTC.")).toBeInTheDocument();
    await userEvent.click(within(box).getByRole("button", { name: "Done" }));
    expect(document.body.textContent).not.toContain("whsec_rotated");
  });

  it("sends a test callback and says what the URL answered", async () => {
    const fake = fakeApi({ ...base, [`POST ${url}/test-callback`]: { body: { statusCode: 204, error: "", durationMs: 42 } } });
    await openSettings();
    await userEvent.click(await screen.findByRole("button", { name: "Send test callback" }));
    expect(await within(await testBox()).findByRole("status")).toHaveTextContent("Answered 204 in 42 ms");
    expect(fake.find("POST", `${url}/test-callback`)).toHaveLength(1);
    expect(fake.find("POST", `${url}/test-callback`)[0].body).toBeUndefined();
    expect(within(await testBox()).queryByRole("alert")).not.toBeInTheDocument();
  });

  it("shows the error text of a callback that got no answer, as text", async () => {
    fakeApi({
      ...base,
      [`POST ${url}/test-callback`]: { body: { statusCode: 0, error: "dial tcp: <b>connection refused</b>", durationMs: 3 } },
    });
    await openSettings();
    await userEvent.click(await screen.findByRole("button", { name: "Send test callback" }));
    const alert = await within(await testBox()).findByRole("alert");
    expect(alert).toHaveTextContent("No answer: dial tcp: <b>connection refused</b>");
    expect(document.body.querySelector("[role=alert] b")).toBeNull();
    expect(screen.queryByText(/Answered/)).not.toBeInTheDocument();
  });

  it("does not take a non-2xx answer or a redirect for a delivery", async () => {
    const answers = [
      { statusCode: 500, error: "", durationMs: 80 },
      { statusCode: 302, error: "the callback URL answered with a redirect, which is not followed", durationMs: 9 },
    ];
    let n = 0;
    fakeApi({ ...base, [`POST ${url}/test-callback`]: () => ({ body: answers[n++] }) });
    await openSettings();
    const button = await screen.findByRole("button", { name: "Send test callback" });
    await userEvent.click(button);
    expect(await within(await testBox()).findByRole("alert")).toHaveTextContent("Answered 500 in 80 ms. Only a 2xx answer is a delivery.");
    expect(within(await testBox()).queryByRole("status")).not.toBeInTheDocument();
    await userEvent.click(button);
    await waitFor(() => expect(within(screen.getByRole("region", { name: "Test callback" })).getByRole("alert")).toHaveTextContent("Answered 302 in 9 ms. the callback URL answered with a redirect, which is not followed"));
  });

  it("clears the last answer when the button is pressed again", async () => {
    let n = 0;
    fakeApi({
      ...base,
      [`POST ${url}/test-callback`]: () => ({ body: { statusCode: n++ === 0 ? 204 : 410, error: "", durationMs: 1 } }),
    });
    await openSettings();
    await userEvent.click(await screen.findByRole("button", { name: "Send test callback" }));
    expect(await within(await testBox()).findByRole("status")).toHaveTextContent("Answered 204");
    await userEvent.click(screen.getByRole("button", { name: "Send test callback" }));
    expect(await within(await testBox()).findByRole("alert")).toHaveTextContent("Answered 410");
    expect(within(await testBox()).queryByRole("status")).not.toBeInTheDocument();
  });

  it("can't send a test callback for a client with no callback URL", async () => {
    const fake = fakeApi({ ...base, [`GET ${url}`]: { body: { ...apiClientFastgateway, callbackUrl: "" } } });
    await openSettings();
    expect(await screen.findByRole("button", { name: "Send test callback" })).toBeDisabled();
    expect(screen.getByText("Save a callback URL first.")).toBeInTheDocument();
    expect(fake.calls.filter((c) => c.method === "POST")).toEqual([]);
  });

  it("shows the server's refusal of a test callback", async () => {
    fakeApi({ ...base, [`POST ${url}/test-callback`]: { status: 409, body: { error: "this client has no callback URL" } } });
    await openSettings();
    await userEvent.click(await screen.findByRole("button", { name: "Send test callback" }));
    expect(await within(await testBox()).findByRole("alert")).toHaveTextContent("this client has no callback URL");
  });

  it("rotates nothing when the confirmation is declined", async () => {
    vi.stubGlobal("confirm", vi.fn(() => false));
    const fake = fakeApi(base);
    await openSettings();
    await userEvent.click(await screen.findByRole("button", { name: "Rotate secret" }));
    expect(fake.calls.filter((c) => c.method === "POST")).toEqual([]);
  });

  it("removes the client after a confirmation that says what goes, then returns to the list", async () => {
    const confirm = vi.fn(() => true);
    vi.stubGlobal("confirm", confirm);
    const fake = fakeApi({
      ...base,
      [`DELETE ${url}`]: { status: 204 },
      "GET /api/admin/api-clients": { body: { items: [] } },
    });
    await openSettings();
    await userEvent.click(await screen.findByRole("button", { name: "Remove client" }));
    expect(confirm).toHaveBeenCalledWith(
      expect.stringContaining("Its keys stop at once, its running reviews end with no callback, and its reviews and dismissals are deleted."),
    );
    expect(fake.find("DELETE", url)).toHaveLength(1);
    await vi.waitFor(() => expect(screen.getByTestId("location")).toHaveTextContent(/^\/api-clients$/));
    expect(await screen.findByText(/No API clients yet/)).toBeInTheDocument();
  });

  it("removes nothing when the confirmation is declined", async () => {
    vi.stubGlobal("confirm", vi.fn(() => false));
    const fake = fakeApi(base);
    await openSettings();
    await userEvent.click(await screen.findByRole("button", { name: "Remove client" }));
    expect(fake.calls.filter((c) => c.method === "DELETE")).toEqual([]);
  });
});

describe("API client: keys", () => {
  const openKeys = async () => {
    renderApp("/api-clients/fastgateway");
    await userEvent.click(await screen.findByRole("tab", { name: "Keys" }));
  };

  it("lists each key's name, prefix, created, expires and last used, never when null", async () => {
    fakeApi(base);
    await openKeys();
    const used = (await screen.findByText("ci")).closest("tr") as HTMLElement;
    expect(used).toHaveTextContent("pgk_ab12cd34");
    expect(used).toHaveTextContent("2026-11-01 08:00 UTC");
    expect(used).toHaveTextContent("2027-01-01 00:00 UTC");
    expect(used).toHaveTextContent("2026-11-10 09:30 UTC");
    const fresh = screen.getByText("staging").closest("tr") as HTMLElement;
    expect(fresh).toHaveTextContent("pgk_ef56gh78");
    expect(within(fresh).getAllByText("never")).toHaveLength(2);
  });

  it("creates a key and shows it once", async () => {
    let reads = 0;
    const fake = fakeApi({
      ...base,
      [`GET ${url}`]: () => ({
        body: reads++ === 0 ? { ...apiClientFastgateway, keys: [] } : apiClientFastgateway,
      }),
      [`POST ${url}/keys`]: { status: 201, body: { key: apiKeyFresh, secret: "pgk_ef56gh78_the-whole-key" } },
    });
    await openKeys();
    await userEvent.type(await screen.findByLabelText("Key name"), "staging");
    await userEvent.click(screen.getByRole("button", { name: "Create key" }));

    const [post] = fake.find("POST", `${url}/keys`);
    expect(post.body).toEqual({ name: "staging", expiresAt: null });
    expect(post.headers.get("X-CSRF-Token")).toBe("csrf-123");
    const box = await screen.findByRole("region", { name: "New API key" });
    expect(box).toHaveTextContent("pgk_ef56gh78_the-whole-key");
    expect(box).toHaveTextContent("Copy this secret now: it is not shown again.");
    expect(within(box).getByRole("button", { name: "Copy API key" })).toBeInTheDocument();
    // The list behind the box has the key by its name and prefix, not by the key.
    expect(await screen.findByText("pgk_ef56gh78")).toBeInTheDocument();

    await userEvent.click(within(box).getByRole("button", { name: "Done" }));
    expect(document.body.textContent).not.toContain("pgk_ef56gh78_the-whole-key");
  });

  it("sends an expiry as the end of that day in UTC", async () => {
    const fake = fakeApi({
      ...base,
      [`POST ${url}/keys`]: { status: 201, body: { key: apiKeyFresh, secret: "k" } },
    });
    await openKeys();
    await userEvent.type(await screen.findByLabelText("Key name"), "short");
    await userEvent.type(screen.getByLabelText("Expires (optional)"), "2027-03-04");
    await userEvent.click(screen.getByRole("button", { name: "Create key" }));
    await screen.findByRole("region", { name: "New API key" });
    expect(fake.find("POST", `${url}/keys`)[0].body).toEqual({ name: "short", expiresAt: "2027-03-04T23:59:59.000Z" });
  });

  it("revokes a key after a confirmation", async () => {
    const confirm = vi.fn(() => true);
    vi.stubGlobal("confirm", confirm);
    const fake = fakeApi({ ...base, [`DELETE ${url}/keys/7`]: { status: 204 } });
    await openKeys();
    const row = (await screen.findByText("ci")).closest("tr") as HTMLElement;
    await userEvent.click(within(row).getByRole("button", { name: "Revoke" }));
    expect(confirm).toHaveBeenCalledWith(expect.stringContaining("ci"));
    expect(fake.find("DELETE", `${url}/keys/7`)).toHaveLength(1);
    expect(fake.find("DELETE", `${url}/keys/7`)[0].headers.get("X-CSRF-Token")).toBe("csrf-123");
  });

  it("revokes nothing when the confirmation is declined", async () => {
    vi.stubGlobal("confirm", vi.fn(() => false));
    const fake = fakeApi(base);
    await openKeys();
    const row = (await screen.findByText("ci")).closest("tr") as HTMLElement;
    await userEvent.click(within(row).getByRole("button", { name: "Revoke" }));
    expect(fake.calls.filter((c) => c.method === "DELETE")).toEqual([]);
  });

  const createKey = async (fake: ReturnType<typeof fakeApi>) => {
    await openKeys();
    await userEvent.type(await screen.findByLabelText("Key name"), "staging");
    await userEvent.click(screen.getByRole("button", { name: "Create key" }));
    const box = await screen.findByRole("region", { name: "New API key" });
    expect(fake.find("POST", `${url}/keys`)).toHaveLength(1);
    return box;
  };
  const keyAnswer = { status: 201, body: { key: apiKeyFresh, secret: "pgk_ef56gh78_the-whole-key" } };

  it("keeps a new key on screen across a tab switch until Done", async () => {
    const fake = fakeApi({ ...base, [`POST ${url}/keys`]: keyAnswer });
    const box = await createKey(fake);
    await userEvent.click(screen.getByRole("tab", { name: "Settings" }));
    expect(screen.getByRole("region", { name: "New API key" })).toHaveTextContent("pgk_ef56gh78_the-whole-key");
    await userEvent.click(screen.getByRole("tab", { name: "Reviews" }));
    await userEvent.click(screen.getByRole("tab", { name: "Keys" }));
    expect(screen.getByRole("region", { name: "New API key" })).toHaveTextContent("pgk_ef56gh78_the-whole-key");
    await userEvent.click(within(screen.getByRole("region", { name: "New API key" })).getByRole("button", { name: "Done" }));
    expect(document.body.textContent).not.toContain("pgk_ef56gh78_the-whole-key");
    expect(box).not.toBeInTheDocument();
  });

  it("keeps a new key when the client fails to load again", async () => {
    let reads = 0;
    const fake = fakeApi({
      ...base,
      [`GET ${url}`]: () => (reads++ === 0 ? { body: apiClientFastgateway } : { status: 500, body: { error: "the store is down" } }),
      [`POST ${url}/keys`]: keyAnswer,
    });
    const box = await createKey(fake);
    // The refetch after the key failed: the page and the key stay, and the failure is told.
    expect(await screen.findByRole("alert")).toHaveTextContent("the store is down");
    expect(screen.getByRole("heading", { name: "fastgateway" })).toBeInTheDocument();
    expect(box).toHaveTextContent("pgk_ef56gh78_the-whole-key");
    expect(screen.getByLabelText("Key name")).toBeInTheDocument();
  });

  it("keeps a new callback secret across a tab switch until Done", async () => {
    vi.stubGlobal("confirm", vi.fn(() => true));
    fakeApi({ ...base, [`POST ${url}/secret`]: { body: { callbackSecret: "whsec_rotated" } } });
    renderApp("/api-clients/fastgateway");
    await userEvent.click(await screen.findByRole("tab", { name: "Settings" }));
    await userEvent.click(await screen.findByRole("button", { name: "Rotate secret" }));
    await screen.findByRole("region", { name: "New callback secret" });
    await userEvent.click(screen.getByRole("tab", { name: "Keys" }));
    const box = screen.getByRole("region", { name: "New callback secret" });
    expect(box).toHaveTextContent("whsec_rotated");
    await userEvent.click(within(box).getByRole("button", { name: "Done" }));
    expect(document.body.textContent).not.toContain("whsec_rotated");
  });

  it("keeps a secret that was not yet closed when the next one is made", async () => {
    vi.stubGlobal("confirm", vi.fn(() => true));
    const fake = fakeApi({
      ...base,
      [`POST ${url}/keys`]: keyAnswer,
      [`POST ${url}/secret`]: { body: { callbackSecret: "whsec_rotated" } },
    });
    await createKey(fake);
    await userEvent.click(screen.getByRole("tab", { name: "Settings" }));
    await userEvent.click(await screen.findByRole("button", { name: "Rotate secret" }));
    await screen.findByRole("region", { name: "New callback secret" });
    expect(screen.getByRole("region", { name: "New API key" })).toHaveTextContent("pgk_ef56gh78_the-whole-key");
  });
});

describe("API client: moving between clients", () => {
  it("fills the settings from the client in the address, never from the one before", async () => {
    const docsBot = { ...apiClientFastgateway, name: "docs-bot", callbackUrl: "https://docs.example.com/cb" };
    fakeApi({ ...base, "GET /api/admin/api-clients/docs-bot": { body: docsBot } });
    const { go } = renderApp("/api-clients/docs-bot");
    await userEvent.click(await screen.findByRole("tab", { name: "Settings" }));
    expect(await screen.findByLabelText("Callback URL")).toHaveValue("https://docs.example.com/cb");
    go("/api-clients/fastgateway");
    expect(await screen.findByRole("heading", { name: "fastgateway" })).toBeInTheDocument();
    await userEvent.click(await screen.findByRole("tab", { name: "Settings" }));
    expect(await screen.findByLabelText("Callback URL")).toHaveValue("https://fastgateway.example.com/hooks/pergent");
    // docs-bot is in the cache now: no loading page between, so a form that kept its state would show fastgateway's.
    go("/api-clients/docs-bot");
    expect(await screen.findByRole("heading", { name: "docs-bot" })).toBeInTheDocument();
    await userEvent.click(await screen.findByRole("tab", { name: "Settings" }));
    expect(await screen.findByLabelText("Callback URL")).toHaveValue("https://docs.example.com/cb");
  });
});

describe("API client: reviews", () => {
  const reviews = `${url}/reviews`;

  it("lists the client's reviews, newest first, each linked to its page", async () => {
    const fake = fakeApi({ ...base, [`GET ${reviews}`]: { body: { items: apiReviewRows, nextCursor: "" } } });
    renderApp("/api-clients/fastgateway");
    const link = await screen.findByRole("link", { name: "change-1042" });
    expect(link).toHaveAttribute("href", "/api-clients/fastgateway/reviews/0f1e2d3c4b5a");
    const row = link.closest("tr") as HTMLElement;
    expect(row).toHaveTextContent("payments");
    expect(row).toHaveTextContent("Add the retry loop");
    expect(row).toHaveTextContent("Completed");
    expect(row).toHaveTextContent("Blocking issues");
    expect(row).toHaveTextContent("2026-11-10 09:00 UTC");
    expect(row).toHaveTextContent("2026-11-10 09:04 UTC");
    const queued = screen.getByRole("link", { name: "change-1043" }).closest("tr") as HTMLElement;
    expect(queued).toHaveTextContent("Queued");
    expect(within(queued).queryByText("Blocking issues")).not.toBeInTheDocument();
    expect(screen.getAllByRole("row").slice(1)).toEqual([queued, row]);
    expect(fake.calls.filter((c) => c.url.includes("/reviews")).map((c) => c.url)).toEqual([reviews]);
    expect(screen.queryByRole("button", { name: /re-run/i })).toBeNull();
    expect(screen.queryByRole("button", { name: "Load more" })).toBeNull();
  });

  it("says so when there are none", async () => {
    fakeApi({ ...base, [`GET ${reviews}`]: { body: { items: [], nextCursor: "" } } });
    renderApp("/api-clients/fastgateway");
    expect(await screen.findByText("No reviews yet.")).toBeInTheDocument();
  });

  it("filters by tenant, subject and status, with exactly that query string", async () => {
    const filtered = `${reviews}?tenant=payments&subject=change-1042&status=completed`;
    const fake = fakeApi({
      ...base,
      [`GET ${reviews}`]: { body: { items: apiReviewRows, nextCursor: "" } },
      [`GET ${filtered}`]: { body: { items: [apiReviewRowDone], nextCursor: "" } },
    });
    renderApp("/api-clients/fastgateway");
    await screen.findByRole("link", { name: "change-1043" });
    await userEvent.type(screen.getByLabelText("Tenant"), "payments");
    await userEvent.type(screen.getByLabelText("Subject"), "change-1042");
    await userEvent.selectOptions(screen.getByLabelText("Status"), "completed");
    // Nothing is asked for until the filter is applied.
    expect(fake.calls.filter((c) => c.url.includes("/reviews?"))).toEqual([]);
    await userEvent.click(screen.getByRole("button", { name: "Filter" }));
    expect(await screen.findByRole("link", { name: "change-1042" })).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "change-1043" })).not.toBeInTheDocument();
    expect(fake.calls.filter((c) => c.url.includes("/reviews?")).map((c) => c.url)).toEqual([filtered]);
  });

  it("offers every status the API has, and leaves empty filters out of the query", async () => {
    const onlyFailed = `${reviews}?status=failed`;
    const fake = fakeApi({
      ...base,
      [`GET ${reviews}`]: { body: { items: apiReviewRows, nextCursor: "" } },
      [`GET ${onlyFailed}`]: { body: { items: [], nextCursor: "" } },
    });
    renderApp("/api-clients/fastgateway");
    await screen.findByRole("link", { name: "change-1043" });
    expect(within(screen.getByLabelText("Status")).getAllByRole("option").map((o) => o.textContent)).toEqual([
      "Any status",
      "Queued",
      "Running",
      "Completed",
      "Failed",
      "Superseded",
    ]);
    await userEvent.selectOptions(screen.getByLabelText("Status"), "failed");
    await userEvent.click(screen.getByRole("button", { name: "Filter" }));
    expect(await screen.findByText("No reviews match.")).toBeInTheDocument();
    expect(fake.find("GET", onlyFailed)).toHaveLength(1);
  });

  it("loads the next page with the cursor, keeping the filter", async () => {
    const filtered = `${reviews}?tenant=payments`;
    const next = `${reviews}?tenant=payments&cursor=c-1`;
    const fake = fakeApi({
      ...base,
      [`GET ${reviews}`]: { body: { items: [], nextCursor: "" } },
      [`GET ${filtered}`]: { body: { items: [apiReviewRowQueued], nextCursor: "c-1" } },
      [`GET ${next}`]: { body: { items: [apiReviewRowDone], nextCursor: "" } },
    });
    renderApp("/api-clients/fastgateway");
    await userEvent.type(await screen.findByLabelText("Tenant"), "payments");
    await userEvent.click(screen.getByRole("button", { name: "Filter" }));
    await screen.findByRole("link", { name: "change-1043" });
    await userEvent.click(screen.getByRole("button", { name: "Load more" }));
    expect(await screen.findByRole("link", { name: "change-1042" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "change-1043" })).toBeInTheDocument();
    expect(fake.find("GET", next)).toHaveLength(1);
    expect(screen.queryByRole("button", { name: "Load more" })).not.toBeInTheDocument();
  });

  it("shows the server's text when the list is refused", async () => {
    fakeApi({ ...base, [`GET ${reviews}`]: { status: 400, body: { error: "status must be one of queued" } } });
    renderApp("/api-clients/fastgateway");
    expect(await screen.findByRole("alert")).toHaveTextContent("status must be one of queued");
  });
});
