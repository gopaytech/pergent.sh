import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { SecurityView } from "../api";
import { fakeApi } from "../test/fakeApi";
import {
  repoDetail,
  repoPayments,
  repoToolsPaused,
  reviewBlocking,
  securityScanComplete,
  securityScanFailed,
  securityScanPartial,
  securityScanRunning,
  securityScanScoped,
  securityView,
  ssoAdmin,
} from "../test/fixtures";
import { renderApp } from "../test/render";

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

const fakeClock = { toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "Date"] as const };

// settle lets the pending fetches and renders finish under fake timers.
async function settle() {
  for (let i = 0; i < 20; i++) {
    await act(async () => {
      await new Promise<void>((r) => setImmediate(r));
      await vi.advanceTimersByTimeAsync(1);
    });
  }
}

const sec = "/api/repositories/main/acme/payments/security";
const open = "/repos/main/acme/payments?tab=security";

const routes = (view: SecurityView, role: "admin" | "viewer" = "admin") => ({
  "GET /api/me": { body: ssoAdmin },
  "GET /api/repositories/main/acme/payments": { body: repoDetail(repoPayments, role) },
  "GET /api/reviews?project=acme%2Fpayments&days=90": { body: { items: [reviewBlocking], nextCursor: "" } },
  [`GET ${sec}`]: { body: view },
  [`GET ${sec}/scans`]: { body: { scans: [] } },
  [`GET ${sec}/findings?state=open`]: { body: { findings: [], truncated: false } },
});

const withLast = (last: SecurityView["last"]): SecurityView => ({ ...securityView, last });

describe("Security", () => {
  it("shows the counts and the last scan", async () => {
    fakeApi(routes(securityView));
    renderApp(open);
    expect(await screen.findByText("Critical 1 · High 2 · Medium 3 · Low 4 · Needs validation 2")).toBeInTheDocument();
    const card = screen.getByRole("region", { name: "Last scan" });
    expect(card).toHaveTextContent("Complete");
    expect(card).toHaveTextContent("20m 0s · 5k tokens · main · 0123456 · skill security-scan");
    expect(card).not.toHaveTextContent("Reason:");
    expect(screen.getByRole("tab", { name: "Security" })).toHaveAttribute("aria-selected", "true");
  });

  it("says so when there is no scan yet", async () => {
    fakeApi(routes(withLast(null)));
    renderApp(open);
    expect(await screen.findByText("No scan yet.")).toBeInTheDocument();
  });

  it("a partial scan shows its reason", async () => {
    fakeApi(routes(withLast(securityScanPartial)));
    renderApp(open);
    expect(await screen.findByText("Reason: timeout")).toBeInTheDocument();
    expect(screen.getByText("Partial")).toBeInTheDocument();
    // The usage came from the stream: sub-agent tokens are missing.
    expect(screen.getByText("Sub-agent tokens are missing from this count.")).toBeInTheDocument();
  });

  it("a failed scan shows its reason, as text", async () => {
    const failed = { ...securityScanFailed, reason: "the <b>Job</b> could not start" };
    fakeApi(routes(withLast(failed)));
    const { container } = renderApp(open);
    expect(await screen.findByText("Reason: the <b>Job</b> could not start")).toBeInTheDocument();
    expect(container.querySelector("b")).toBeNull();
    expect(screen.getByText("Failed")).toBeInTheDocument();
  });

  it("shows the cancelled reason as it is", async () => {
    fakeApi(routes(withLast({ ...securityScanPartial, reason: "cancelled" })));
    renderApp(open);
    expect(await screen.findByText("Reason: cancelled")).toBeInTheDocument();
  });

  it("Skill updated line", async () => {
    fakeApi(routes(withLast({ ...securityScanComplete, skillUpdated: true })));
    renderApp(open);
    expect(await screen.findByText("Skill updated: some findings may show as new")).toBeInTheDocument();
  });

  it("a viewer gets no Start scan or Cancel", async () => {
    fakeApi(routes({ ...securityView, canManage: false, canStart: false, running: securityScanRunning }, "viewer"));
    renderApp(open);
    await screen.findByText("Critical 1 · High 2 · Medium 3 · Low 4 · Needs validation 2");
    expect(screen.queryByRole("button", { name: "Start scan" })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Start scan" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Running" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Cancel" })).not.toBeInTheDocument();
  });

  it("a paused repository shows a note, not an error, and no Start for a viewer", async () => {
    fakeApi({
      ...routes({ ...securityView, canManage: false, canStart: false }, "viewer"),
      "GET /api/repositories/main/acme/tools": { body: repoDetail(repoToolsPaused, "viewer") },
      "GET /api/repositories/main/acme/tools/security": { body: { ...securityView, canManage: false, canStart: false } },
      "GET /api/repositories/main/acme/tools/security/findings?state=open": { body: { findings: [], truncated: false } },
    });
    renderApp("/repos/main/acme/tools?tab=security");
    await screen.findByText("Critical 1 · High 2 · Medium 3 · Low 4 · Needs validation 2");
    expect(screen.queryByRole("button", { name: "Start scan" })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Start scan" })).not.toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("a maintainer of a paused repository sees Start scan off, with the reason as a note", async () => {
    fakeApi({
      ...routes(securityView),
      "GET /api/repositories/main/acme/tools": { body: repoDetail(repoToolsPaused, "maintainer") },
      "GET /api/repositories/main/acme/tools/security": { body: { ...securityView, canStart: false } },
      "GET /api/repositories/main/acme/tools/security/findings?state=open": { body: { findings: [], truncated: false } },
    });
    renderApp("/repos/main/acme/tools?tab=security");
    expect(await screen.findByText("Scans are off while the repository is paused.")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Start scan" })).toBeDisabled();
    expect(screen.queryByRole("link", { name: "Start scan" })).not.toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  const off = "Start scan is off: an admin must set securityJobEgress.cidrs, or networkPolicy.enabled: false, in the Helm values first";

  it("Start scan off shows the reason", async () => {
    fakeApi(routes({ ...securityView, canStart: false, startOff: off }));
    renderApp(open);
    expect(await screen.findByText(off)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Start scan" })).toBeDisabled();
    expect(screen.queryByRole("link", { name: "Start scan" })).not.toBeInTheDocument();
  });

  // The Start scan page: the tab with start=1.
  const startPage = `${open}&start=1`;
  const location = () => screen.getByTestId("location");
  // A view whose Start page has the given scope settings.
  const withStart = (start: Partial<SecurityView["start"]>): SecurityView => ({ ...securityView, start: { ...securityView.start, ...start } });
  const from2 = { id: securityScanPartial.id, number: 2 };
  const startButton = () => screen.getByRole("button", { name: "Start scan" });

  it("Start scan is a link to the start page", async () => {
    const user = userEvent.setup();
    fakeApi(routes(securityView));
    renderApp(`${open}&severity=high`);
    const link = await screen.findByRole("link", { name: "Start scan" });
    const href = link.getAttribute("href") ?? "";
    expect(href).toContain("tab=security");
    expect(href).toContain("start=1");
    // The findings list's filters stay in the address.
    expect(href).toContain("severity=high");
    await user.click(link);
    expect(await screen.findByRole("heading", { name: "Start a security scan" })).toBeInTheDocument();
    expect(location()).toHaveTextContent("start=1");
    expect(screen.getByText("The scan reads the default branch and runs as a Job.")).toBeInTheDocument();
    // The page takes the place of the summary.
    expect(screen.queryByRole("region", { name: "Last scan" })).not.toBeInTheDocument();
  });

  it("the start page shows the model, limits and last cost", async () => {
    fakeApi(routes(securityView));
    renderApp(startPage);
    const facts = await screen.findByRole("region", { name: "What it uses" });
    expect(within(facts).getByText("Model: Qwen")).toBeInTheDocument();
    expect(within(facts).getByText("Steps, main agent: 120")).toBeInTheDocument();
    expect(within(facts).getByText("Steps, sub-agents: 60")).toBeInTheDocument();
    expect(within(facts).getByText("Timeout: 1h 0m")).toBeInTheDocument();
    expect(within(facts).getByText("Last scan: 5k tokens in 20m 0s")).toBeInTheDocument();
  });

  it("the start page words steps from the skill and no earlier scan", async () => {
    const start = { ...securityView.start, stepsFromSkill: true, maxStepsFromSkill: true, subagentMaxStepsFromSkill: true, maxSteps: 600, subagentMaxSteps: 300, lastTokens: null, lastSeconds: null };
    fakeApi(routes({ ...securityView, start }));
    renderApp(startPage);
    const facts = await screen.findByRole("region", { name: "What it uses" });
    expect(within(facts).getByText("Steps, main agent: from the skill (600)")).toBeInTheDocument();
    expect(within(facts).getByText("No earlier scan to compare.")).toBeInTheDocument();
  });

  it("each step limit says from the skill when its own setting is unset", async () => {
    const start = { ...securityView.start, stepsFromSkill: false, maxStepsFromSkill: false, subagentMaxStepsFromSkill: true, maxSteps: 200, subagentMaxSteps: 100 };
    fakeApi(routes({ ...securityView, start }));
    renderApp(startPage);
    const facts = await screen.findByRole("region", { name: "What it uses" });
    expect(within(facts).getByText("Steps, main agent: 200")).toBeInTheDocument();
    expect(within(facts).getByText("Steps, sub-agents: from the skill (100)")).toBeInTheDocument();
  });

  it("the start page sends a full Fresh scan with nothing ticked, then opens the new scan", async () => {
    const user = userEvent.setup();
    const fake = fakeApi({ ...routes(securityView), [`POST ${sec}/scans`]: { status: 202, body: { scan: { ...securityScanRunning, id: "s9" } } } });
    renderApp(startPage);
    await screen.findByRole("heading", { name: "Start a security scan" });
    expect(fake.find("POST", `${sec}/scans`)).toHaveLength(0);
    await user.click(startButton());
    const posts = fake.find("POST", `${sec}/scans`);
    expect(posts).toHaveLength(1);
    expect(JSON.stringify(posts[0].body)).toBe('{"categories":[],"mode":"fresh"}');
    await waitFor(() => expect(location()).toHaveTextContent("scan=s9"));
    expect(location()).toHaveTextContent("tab=security");
    expect(location()).not.toHaveTextContent("start=1");
    expect(screen.queryByRole("heading", { name: "Start a security scan" })).not.toBeInTheDocument();
  });

  it("Back after a start goes to the summary, not the start page", async () => {
    const user = userEvent.setup();
    fakeApi({ ...routes(securityView), [`POST ${sec}/scans`]: { status: 202, body: { scan: { ...securityScanRunning, id: "s9" } } } });
    const { back } = renderApp(open);
    await user.click(await screen.findByRole("link", { name: "Start scan" }));
    await user.click(await screen.findByRole("button", { name: "Start scan" }));
    await waitFor(() => expect(location()).toHaveTextContent("scan=s9"));
    // The start replaced the start page in the history.
    await act(async () => back());
    await waitFor(() => expect(location()).not.toHaveTextContent("scan=s9"));
    expect(location()).not.toHaveTextContent("start=1");
    expect(location()).toHaveTextContent("tab=security");
    expect(await screen.findByRole("region", { name: "Last scan" })).toBeInTheDocument();
  });

  it("the start page lists 8 core classes and 10 domains, none ticked", async () => {
    fakeApi(routes(securityView));
    renderApp(startPage);
    const cats = await screen.findByRole("region", { name: "Categories" });
    expect(within(within(cats).getByRole("group", { name: "Core classes" })).getAllByRole("checkbox")).toHaveLength(8);
    expect(within(within(cats).getByRole("group", { name: "Domains" })).getAllByRole("checkbox")).toHaveLength(10);
    for (const c of within(cats).getAllByRole("checkbox")) expect(c).not.toBeChecked();
    expect(within(cats).getByText("None ticked: a full scan.")).toBeInTheDocument();
  });

  it("the start page sends the picked categories and Continue", async () => {
    const user = userEvent.setup();
    const fake = fakeApi({
      ...routes(withStart({ continueFrom: from2, defaultMode: "continue" })),
      [`POST ${sec}/scans`]: { status: 202, body: { scan: securityScanRunning } },
    });
    renderApp(startPage);
    // Picked in the reverse of the contract order: the body is in contract order.
    await user.click(await screen.findByRole("checkbox", { name: "Obvious things" }));
    await user.click(screen.getByRole("checkbox", { name: "Injection" }));
    await user.click(startButton());
    const posts = fake.find("POST", `${sec}/scans`);
    expect(posts).toHaveLength(1);
    expect(JSON.stringify(posts[0].body)).toBe(`{"categories":["injection","obvious"],"mode":"continue","continueFrom":"${securityScanPartial.id}"}`);
  });

  it("Select all and Clear work per group", async () => {
    const user = userEvent.setup();
    const fake = fakeApi({ ...routes(securityView), [`POST ${sec}/scans`]: { status: 202, body: { scan: securityScanRunning } } });
    renderApp(startPage);
    const core = await screen.findByRole("group", { name: "Core classes" });
    const domains = screen.getByRole("group", { name: "Domains" });
    await user.click(within(core).getByRole("button", { name: "Select all Core classes" }));
    for (const c of within(core).getAllByRole("checkbox")) expect(c).toBeChecked();
    for (const c of within(domains).getAllByRole("checkbox")) expect(c).not.toBeChecked();
    await user.click(within(core).getByRole("button", { name: "Clear Core classes" }));
    for (const c of within(core).getAllByRole("checkbox")) expect(c).not.toBeChecked();
    // Select all sends the group's keys in contract order: a scoped scan, not
    // a full one. Start opens the new scan, so it comes last.
    await user.click(within(core).getByRole("button", { name: "Select all Core classes" }));
    await user.click(startButton());
    expect(JSON.stringify(fake.find("POST", `${sec}/scans`)[0].body)).toBe(
      '{"categories":["injection","access-control","resource-file","crypto-secrets","business-logic","feature-abuse","chained","obvious"],"mode":"fresh"}',
    );
  });

  it("Clear in one group leaves the other group's ticks", async () => {
    const user = userEvent.setup();
    fakeApi(routes(securityView));
    renderApp(startPage);
    const core = await screen.findByRole("group", { name: "Core classes" });
    const domains = screen.getByRole("group", { name: "Domains" });
    await user.click(within(domains).getByRole("button", { name: "Select all Domains" }));
    await user.click(within(core).getByRole("checkbox", { name: "Injection" }));
    await user.click(within(domains).getByRole("button", { name: "Clear Domains" }));
    for (const c of within(domains).getAllByRole("checkbox")) expect(c).not.toBeChecked();
    expect(within(core).getByRole("checkbox", { name: "Injection" })).toBeChecked();
  });

  it("Continue is the default after a partial scan", async () => {
    const user = userEvent.setup();
    const fake = fakeApi({
      ...routes(withStart({ continueFrom: from2, defaultMode: "continue" })),
      [`POST ${sec}/scans`]: { status: 202, body: { scan: securityScanRunning } },
    });
    renderApp(startPage);
    expect(await screen.findByRole("radio", { name: "Continue from scan #2" })).toBeChecked();
    expect(screen.getByRole("radio", { name: "Fresh" })).not.toBeChecked();
    await user.click(startButton());
    expect(fake.find("POST", `${sec}/scans`)[0].body).toEqual({ categories: [], mode: "continue", continueFrom: securityScanPartial.id });
  });

  it("Fresh is the default after a complete scan, and Continue is offered", async () => {
    const user = userEvent.setup();
    const fake = fakeApi({
      ...routes(withStart({ continueFrom: from2, defaultMode: "fresh" })),
      [`POST ${sec}/scans`]: { status: 202, body: { scan: securityScanRunning } },
    });
    renderApp(startPage);
    expect(await screen.findByRole("radio", { name: "Fresh" })).toBeChecked();
    expect(screen.getByRole("radio", { name: "Continue from scan #2" })).not.toBeChecked();
    await user.click(startButton());
    expect(fake.find("POST", `${sec}/scans`)[0].body).toEqual({ categories: [], mode: "fresh" });
  });

  it("only Fresh with no scan to continue from", async () => {
    fakeApi(routes(securityView));
    renderApp(startPage);
    const mode = await screen.findByRole("region", { name: "Mode" });
    expect(within(mode).getAllByRole("radio")).toHaveLength(1);
    expect(within(mode).getByRole("radio", { name: "Fresh" })).toBeChecked();
    expect(within(mode).queryByRole("radio", { name: /Continue/ })).not.toBeInTheDocument();
  });

  it("each visit starts from the defaults", async () => {
    const user = userEvent.setup();
    fakeApi(routes(withStart({ continueFrom: from2, defaultMode: "continue" })));
    renderApp(startPage);
    await user.click(await screen.findByRole("checkbox", { name: "Injection" }));
    await user.click(screen.getByRole("radio", { name: "Fresh" }));
    await user.click(screen.getByRole("link", { name: "Cancel" }));
    await user.click(await screen.findByRole("link", { name: "Start scan" }));
    expect(await screen.findByRole("checkbox", { name: "Injection" })).not.toBeChecked();
    expect(screen.getByRole("radio", { name: "Continue from scan #2" })).toBeChecked();
  });

  it("with scopeOff, one line and a full Fresh scan", async () => {
    const user = userEvent.setup();
    const line = "the scan image is too old for categories: use v0.15.0 or newer";
    const fake = fakeApi({
      ...routes(withStart({ scopeOff: line, continueFrom: from2, defaultMode: "continue" })),
      [`POST ${sec}/scans`]: { status: 202, body: { scan: securityScanRunning } },
    });
    renderApp(startPage);
    expect(await screen.findByText(line)).toBeInTheDocument();
    expect(screen.queryByRole("checkbox")).not.toBeInTheDocument();
    expect(screen.queryByRole("radio")).not.toBeInTheDocument();
    await user.click(startButton());
    expect(fake.find("POST", `${sec}/scans`)[0].body).toEqual({ categories: [], mode: "fresh" });
  });

  it("shows the reason and no form when you cannot start", async () => {
    const cases: [string, SecurityView, "admin" | "viewer", string][] = [
      ["viewer", { ...securityView, canManage: false, canStart: false }, "viewer", "Only maintainers of this repository and admins can start a scan."],
      ["running", { ...securityView, canStart: false, running: securityScanRunning }, "admin", `Scan ${securityScanRunning.number} is running.`],
      ["queued", { ...securityView, canStart: false, running: { ...securityScanRunning, state: "queued" } }, "admin", `Scan ${securityScanRunning.number} is queued.`],
      ["startOff", { ...securityView, canStart: false, startOff: off }, "admin", off],
    ];
    for (const [name, view, role, why] of cases) {
      const fake = fakeApi(routes(view, role));
      const { unmount } = renderApp(startPage);
      expect(await screen.findByText(why), name).toBeInTheDocument();
      expect(screen.getByRole("link", { name: "← Security" }), name).toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Start scan" }), name).not.toBeInTheDocument();
      expect(screen.queryByRole("checkbox"), name).not.toBeInTheDocument();
      expect(fake.find("POST", `${sec}/scans`), name).toHaveLength(0);
      unmount();
    }
  });

  it("shows the paused reason and no form on a paused repository", async () => {
    fakeApi({
      ...routes(securityView),
      "GET /api/repositories/main/acme/tools": { body: repoDetail(repoToolsPaused, "maintainer") },
      "GET /api/repositories/main/acme/tools/security": { body: { ...securityView, canStart: false } },
    });
    renderApp("/repos/main/acme/tools?tab=security&start=1");
    expect(await screen.findByText("Scans are off while the repository is paused.")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "← Security" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Start scan" })).not.toBeInTheDocument();
    expect(screen.queryByRole("checkbox")).not.toBeInTheDocument();
  });

  it("a refusal stays readable on the page", async () => {
    const user = userEvent.setup();
    let posted = false;
    fakeApi({
      ...routes(securityView),
      [`GET ${sec}`]: () => ({ body: posted ? { ...securityView, canStart: false, running: securityScanRunning } : securityView }),
      [`POST ${sec}/scans`]: () => {
        posted = true;
        return { status: 409, body: { error: "a security scan is already running", scan: securityScanRunning } };
      },
    });
    renderApp(startPage);
    await screen.findByRole("heading", { name: "Start a security scan" });
    await user.click(startButton());
    const note = await screen.findByRole("note", { name: "Start scan refused" });
    expect(within(note).getByText("a security scan is already running")).toBeInTheDocument();
    // The refresh shows the running scan: the form goes, the error stays.
    expect(await screen.findByText(`Scan ${securityScanRunning.number} is running.`)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Start scan" })).not.toBeInTheDocument();
    expect(screen.getByText("a security scan is already running")).toBeInTheDocument();
    const link = screen.getByRole("link", { name: `Open scan ${securityScanRunning.number}` });
    expect(link.getAttribute("href")).toContain(`scan=${securityScanRunning.id}`);
    expect(link.getAttribute("href")).not.toContain("start=1");
    expect(location()).toHaveTextContent("start=1");
  });

  it("Fresh is checked when the scan to continue from goes away while the page is open", async () => {
    const user = userEvent.setup();
    const gone = "the scan to continue from is no longer the newest scan that keeps its state: open Start scan again";
    let posted = false;
    const fake = fakeApi({
      ...routes(securityView),
      [`GET ${sec}`]: () => ({
        body: posted ? withStart({ continueFrom: null, defaultMode: "fresh" }) : withStart({ continueFrom: from2, defaultMode: "continue" }),
      }),
      [`POST ${sec}/scans`]: () => {
        const first = !posted;
        posted = true;
        return first ? { status: 409, body: { error: gone } } : { status: 202, body: { scan: securityScanRunning } };
      },
    });
    renderApp(startPage);
    expect(await screen.findByRole("radio", { name: "Continue from scan #2" })).toBeChecked();
    await user.click(startButton());
    expect(await screen.findByText(gone)).toBeInTheDocument();
    // No scan in the answer: no link to one.
    expect(screen.queryByRole("link", { name: /Open scan/ })).not.toBeInTheDocument();
    await waitFor(() => expect(screen.queryByRole("radio", { name: /Continue/ })).not.toBeInTheDocument());
    expect(screen.getByRole("radio", { name: "Fresh" })).toBeChecked();
    await user.click(startButton());
    expect(fake.find("POST", `${sec}/scans`)[1].body).toEqual({ categories: [], mode: "fresh" });
  });

  it("a finding or a scan in the address wins over start=1", async () => {
    fakeApi(routes(securityView));
    const { unmount } = renderApp(`${startPage}&scan=${securityScanRunning.id}`);
    expect(await screen.findByRole("link", { name: "Back to findings" })).toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "Start a security scan" })).not.toBeInTheDocument();
    unmount();
    fakeApi(routes(securityView));
    renderApp(`${startPage}&finding=7`);
    expect(await screen.findByRole("link", { name: "Back to findings" })).toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "Start a security scan" })).not.toBeInTheDocument();
  });

  it("Cancel goes back to the summary", async () => {
    const user = userEvent.setup();
    const fake = fakeApi(routes(securityView));
    renderApp(`${startPage}&severity=high`);
    await user.click(await screen.findByRole("link", { name: "Cancel" }));
    expect(await screen.findByRole("region", { name: "Last scan" })).toBeInTheDocument();
    expect(location()).toHaveTextContent("tab=security");
    expect(location()).toHaveTextContent("severity=high");
    expect(location()).not.toHaveTextContent("start=1");
    expect(fake.find("POST", `${sec}/scans`)).toHaveLength(0);
  });

  it("← Security goes back to the summary", async () => {
    const user = userEvent.setup();
    fakeApi(routes(securityView));
    renderApp(startPage);
    await user.click(await screen.findByRole("link", { name: "← Security" }));
    expect(await screen.findByRole("region", { name: "Last scan" })).toBeInTheDocument();
    expect(location()).not.toHaveTextContent("start=1");
  });

  // seedStale puts the Security scans page and the Overview in the cache and
  // reads whether each is marked stale.
  const seedStale = (client: ReturnType<typeof renderApp>["client"]) => {
    const list = ["security-scan-list", "", "", 90, ""];
    const overview = ["overview", 90];
    client.setQueryData(list, { items: [], nextCursor: "" });
    client.setQueryData(overview, {});
    return () => [client.getQueryState(list)?.isInvalidated, client.getQueryState(overview)?.isInvalidated];
  };

  it("Start marks the Security scans list and the Overview stale", async () => {
    const user = userEvent.setup();
    fakeApi({ ...routes(securityView), [`POST ${sec}/scans`]: { status: 202, body: { scan: securityScanRunning } } });
    const { client } = renderApp(startPage);
    const stale = seedStale(client);
    expect(stale()).toEqual([false, false]);
    await screen.findByRole("heading", { name: "Start a security scan" });
    await user.click(startButton());
    await waitFor(() => expect(stale()).toEqual([true, true]));
  });

  it("Cancel of a running scan marks the Security scans list and the Overview stale", async () => {
    const user = userEvent.setup();
    fakeApi({
      ...routes({ ...securityView, canStart: false, running: securityScanRunning }),
      [`POST ${sec}/scans/${securityScanRunning.id}/cancel`]: { body: { scan: securityScanRunning } },
    });
    vi.spyOn(window, "confirm").mockReturnValue(true);
    const { client } = renderApp(open);
    const stale = seedStale(client);
    expect(stale()).toEqual([false, false]);
    await user.click(await screen.findByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(stale()).toEqual([true, true]));
  });

  it("the Last scan card shows the categories", async () => {
    fakeApi(routes(securityView));
    const { unmount } = renderApp(open);
    expect(await screen.findByText(/Categories: Full/)).toBeInTheDocument();
    unmount();
    fakeApi(routes(withLast(securityScanScoped)));
    renderApp(open);
    expect(await screen.findByText(/Categories: Injection, Web and auth/)).toBeInTheDocument();
  });

  it("polls while running and stops after", async () => {
    vi.useFakeTimers({ toFake: [...fakeClock.toFake] });
    try {
      let reads = 0;
      const fake = fakeApi({
        ...routes(securityView),
        [`GET ${sec}`]: () => {
          reads++;
          return { body: reads < 3 ? { ...securityView, canStart: false, running: securityScanRunning } : securityView };
        },
      });
      const gets = () => fake.find("GET", sec).length;
      const { unmount } = renderApp(open);
      await settle();
      expect(screen.getByRole("button", { name: "Running" })).toBeDisabled();
      expect(screen.getByRole("button", { name: "Cancel" })).toBeInTheDocument();
      expect(gets()).toBe(1);
      await vi.advanceTimersByTimeAsync(9_000);
      expect(gets()).toBe(1);
      await vi.advanceTimersByTimeAsync(1_000);
      expect(gets()).toBe(2);
      await vi.advanceTimersByTimeAsync(10_000);
      // The third answer has no running scan: polling stops.
      expect(gets()).toBe(3);
      await settle();
      expect(screen.getByRole("link", { name: "Start scan" })).toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Cancel" })).not.toBeInTheDocument();
      await vi.advanceTimersByTimeAsync(60_000);
      expect(gets()).toBe(3);
      unmount();
    } finally {
      vi.useRealTimers();
    }
  });

  it("the start page shows the form when the running scan ends", async () => {
    vi.useFakeTimers({ toFake: [...fakeClock.toFake] });
    try {
      let reads = 0;
      fakeApi({
        ...routes(securityView),
        [`GET ${sec}`]: () => {
          reads++;
          return { body: reads < 2 ? { ...securityView, canStart: false, running: securityScanRunning } : securityView };
        },
      });
      const { unmount } = renderApp(startPage);
      await settle();
      expect(screen.getByText(`Scan ${securityScanRunning.number} is running.`)).toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Start scan" })).not.toBeInTheDocument();
      await vi.advanceTimersByTimeAsync(10_000);
      await settle();
      expect(screen.getByRole("button", { name: "Start scan" })).toBeEnabled();
      for (const c of screen.getAllByRole("checkbox")) expect(c).not.toBeChecked();
      unmount();
    } finally {
      vi.useRealTimers();
    }
  });

  it("Cancel asks first, then posts", async () => {
    const fake = fakeApi({
      ...routes({ ...securityView, canStart: false, running: securityScanRunning }),
      [`POST ${sec}/scans/${securityScanRunning.id}/cancel`]: { body: { scan: securityScanRunning } },
    });
    const confirm = vi.spyOn(window, "confirm").mockReturnValueOnce(false).mockReturnValueOnce(true);
    renderApp(open);
    const user = userEvent.setup();
    const cancel = await screen.findByRole("button", { name: "Cancel" });
    const url = `${sec}/scans/${securityScanRunning.id}/cancel`;
    await user.click(cancel);
    expect(confirm).toHaveBeenCalledTimes(1);
    expect(fake.find("POST", url)).toHaveLength(0);
    await user.click(cancel);
    expect(fake.find("POST", url)).toHaveLength(1);
  });
});
