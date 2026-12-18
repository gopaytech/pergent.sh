import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { ModelTestView } from "./api";
import { MeContext } from "./layout/me";
import { ModelTestButton, ModelTestResult, testVerdict } from "./ModelTest";
import { fakeApi } from "./test/fakeApi";
import { ssoAdmin } from "./test/fixtures";

afterEach(() => vi.unstubAllGlobals());

const note = "Sent from the pergent.sh server. Review Jobs may reach the provider by another network path.";
const result = (over: Partial<ModelTestView> = {}): ModelTestView => ({ ok: false, status: 200, ms: 1180, body: "", reason: "", ...over });

describe("testVerdict", () => {
  it.each<[number, string, "ok" | "warn" | "bad", string]>([
    [200, "", "ok", "Passed"],
    [204, "", "ok", "Passed"],
    [429, "", "warn", "Key accepted, rate-limited"],
    [401, "", "bad", "Key rejected"],
    [403, "", "bad", "Key rejected"],
    [404, "", "bad", "Model or URL not found"],
    [500, "", "bad", "Provider error, try again later"],
    [503, "", "bad", "Provider error, try again later"],
    [0, "cannot reach the host", "bad", "Cannot reach the host"],
    [0, "no answer in 30 seconds", "bad", "No answer in 30 seconds"],
    [418, "", "bad", "Failed"],
    [302, "", "bad", "Failed"],
  ])("reads status %i (%j) as %s %j", (status, reason, tone, text) => {
    expect(testVerdict(result({ ok: status >= 200 && status < 300, status, reason }))).toEqual({ tone, text });
  });
});

describe("ModelTestResult", () => {
  it("reads the result, the status and the seconds, then the body and the note", () => {
    const { container } = render(<ModelTestResult r={{ ok: true, status: 200, ms: 1180, body: "{}", reason: "" }} />);
    expect(screen.getByRole("status")).toHaveTextContent(/^Passed · 200 · 1\.2 s$/);
    expect(container.querySelector("pre")).toHaveTextContent("{}");
    expect(container).toHaveTextContent(note);
    expect(container.querySelector("[style]")).toBeNull();
  });

  it("shows no body box when the body is empty, and still the note", () => {
    const { container } = render(<ModelTestResult r={result({ status: 401, ms: 300 })} />);
    expect(screen.getByRole("status")).toHaveTextContent(/^Key rejected · 401 · 0\.3 s$/);
    expect(container.querySelector("pre")).toBeNull();
    expect(container).toHaveTextContent(note);
    expect(container.querySelector("[style]")).toBeNull();
  });

  it("says the reason and no answer when no answer came", () => {
    const { container } = render(<ModelTestResult r={result({ status: 0, ms: 30000, reason: "no answer in 30 seconds" })} />);
    expect(screen.getByRole("status")).toHaveTextContent(/^No answer in 30 seconds · no answer · 30\.0 s$/);
    expect(container.querySelector("pre")).toBeNull();
  });

  it("shows an admin the error text of a host it cannot reach", () => {
    const { container } = render(
      <ModelTestResult r={result({ status: 0, ms: 40, reason: "cannot reach the host", body: "dial tcp: lookup llm.example.com: no such host" })} />,
    );
    expect(screen.getByRole("status")).toHaveTextContent(/^Cannot reach the host · no answer · 0\.0 s$/);
    expect(container.querySelector("pre")).toHaveTextContent("no such host");
  });
});

function renderButton(ui: React.ReactNode) {
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MeContext.Provider value={ssoAdmin}>{ui}</MeContext.Provider>
    </QueryClientProvider>,
  );
}

describe("ModelTestButton", () => {
  it("posts with no body, says Testing… while it waits, then shows the result", async () => {
    let answer: (v: { body: ModelTestView }) => void = () => undefined;
    const fake = fakeApi({ "POST /api/admin/models/m-opus/test": () => new Promise((r) => (answer = r)) });
    renderButton(<ModelTestButton path="/api/admin/models/m-opus/test" />);
    await userEvent.click(screen.getByRole("button", { name: "Test" }));
    const busy = await screen.findByRole("button", { name: "Testing…" });
    expect(busy).toBeDisabled();
    const [post] = fake.find("POST", "/api/admin/models/m-opus/test");
    expect(post.body).toBeUndefined();
    expect(post.headers.get("X-CSRF-Token")).toBe(ssoAdmin.csrfToken);
    answer({ body: { ok: true, status: 200, ms: 940, body: "", reason: "" } });
    expect(await screen.findByRole("status")).toHaveTextContent("Passed · 200 · 0.9 s");
    expect(screen.getByRole("button", { name: "Test" })).toBeEnabled();
  });

  it("sends what body gives, and shows a refusal as an error", async () => {
    const fake = fakeApi({ "POST /api/admin/models/test": { status: 429, body: { error: "a test is already running" } } });
    renderButton(<ModelTestButton path="/api/admin/models/test" body={() => ({ id: "m-opus", baseURL: "" })} />);
    await userEvent.click(screen.getByRole("button", { name: "Test" }));
    expect(await screen.findByText("a test is already running")).toBeInTheDocument();
    expect(fake.find("POST", "/api/admin/models/test")[0].body).toEqual({ id: "m-opus", baseURL: "" });
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
  });

  it("posts nothing when body gives a text, and shows the text", async () => {
    const fake = fakeApi({});
    renderButton(<ModelTestButton path="/api/admin/models/test" body={() => "Type the API key to test."} />);
    await userEvent.click(screen.getByRole("button", { name: "Test" }));
    expect(await screen.findByText("Type the API key to test.")).toBeInTheDocument();
    expect(fake.calls).toHaveLength(0);
  });

  it("takes a label for the button, for a list of entries", () => {
    fakeApi({});
    renderButton(<ModelTestButton path="/api/admin/models/m-opus/test" label="Test Claude Opus" />);
    expect(screen.getByRole("button", { name: "Test Claude Opus" })).toHaveTextContent("Test");
  });
});
