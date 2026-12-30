import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { SecurityEarlyFindingView, SecurityScanDetailView, SecurityScanView } from "../api";
import { fakeApi } from "../test/fakeApi";
import {
  repoDetail,
  repoPayments,
  reviewBlocking,
  securityFindingDismissed,
  securityFindingOpen,
  securityScanComplete,
  securityScanPartial,
  securityScanRunning,
  securityScanScoped,
  securityView,
  ssoAdmin,
  tok,
} from "../test/fixtures";
import { renderApp } from "../test/render";

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

const sec = "/api/repositories/main/acme/payments/security";
const page = (id: string, extra = "") => `/repos/main/acme/payments?tab=security${extra}&scan=${id}`;

const detail = (scan: SecurityScanView, extra: Partial<SecurityScanDetailView> = {}): SecurityScanDetailView => ({
  scan,
  log: "scan started\nread 12 files",
  new: [securityFindingOpen.finding],
  fixed: [{ ...securityFindingDismissed.finding, title: "A key in a test file" }],
  ...extra,
});

const routes = (d: SecurityScanDetailView) => ({
  "GET /api/me": { body: ssoAdmin },
  "GET /api/repositories/main/acme/payments": { body: repoDetail(repoPayments, "admin") },
  "GET /api/reviews?project=acme%2Fpayments&days=90": { body: { items: [reviewBlocking], nextCursor: "" } },
  [`GET ${sec}`]: { body: securityView },
  [`GET ${sec}/findings?state=open`]: { body: { findings: [], truncated: false } },
  [`GET ${sec}/scans`]: { body: { scans: [d.scan] } },
  [`GET ${sec}/scans/${d.scan.id}`]: { body: d },
});

const id = securityScanComplete.id;

describe("SecurityScan", () => {
  it("shows coverage, usage and the log", async () => {
    fakeApi(routes(detail({ ...securityScanComplete, tokens: tok(1_000, 4_000) })));
    renderApp(page(id));
    expect(await screen.findByRole("heading", { name: "Scan 1" })).toBeInTheDocument();
    expect(screen.getByText("Complete")).toBeInTheDocument();
    expect(screen.getByText("Coverage: 12 of 12 planned")).toBeInTheDocument();
    expect(within(screen.getByRole("table", { name: "Tokens" })).getByText("Prompt")).toBeInTheDocument();
    expect(screen.getByText(/scan started/)).toHaveTextContent("read 12 files");
  });

  it("says when no coverage was reported", async () => {
    fakeApi(routes(detail({ ...securityScanComplete, coverage: null })));
    renderApp(page(id));
    expect(await screen.findByText("Coverage not reported")).toBeInTheDocument();
  });

  it("shows the reason as the server wrote it", async () => {
    fakeApi(routes(detail({ ...securityScanPartial, reason: "cancelled" })));
    renderApp(page(securityScanPartial.id));
    expect(await screen.findByText("Reason: cancelled")).toBeInTheDocument();
  });

  it("shows Categories: Full", async () => {
    fakeApi(routes(detail(securityScanComplete)));
    renderApp(page(id));
    expect(await screen.findByText("Categories: Full")).toBeInTheDocument();
    expect(screen.queryByText(/Continued from scan/)).not.toBeInTheDocument();
  });

  it("shows the categories and Continued from scan #4 with its link", async () => {
    const from = { id: "0b9f2c1e-1111-4222-8333-444455556664", number: 4 };
    fakeApi(routes(detail({ ...securityScanScoped, continuedFrom: from })));
    renderApp(page(securityScanScoped.id));
    expect(await screen.findByText("Categories: Injection, Web and auth")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Continued from scan #4" })).toHaveAttribute(
      "href",
      `/repos/main/acme/payments?tab=security&scan=${from.id}`,
    );
  });

  it("shows the continue note as text", async () => {
    const note = "continue ignored: <b>x</b>";
    fakeApi(routes(detail({ ...securityScanScoped, continueNote: note })));
    const { container } = renderApp(page(securityScanScoped.id));
    expect(await screen.findByText(note)).toBeInTheDocument();
    expect(container.querySelector("b")).toBeNull();
  });

  it.each([
    ["not reported", null, null],
    ["none", { count: 0, unread: false }, null],
    ["once", { count: 1, unread: false }, "Compacted 1 time: the context was full, so the model continued from a summary"],
    ["twice", { count: 2, unread: false }, "Compacted 2 times: the context was full, so the model continued from a summary"],
    ["unread", { count: 0, unread: true }, "Could not check for compaction"],
    [
      "counted and unread",
      { count: 2, unread: true },
      "Compacted 2 times: the context was full, so the model continued from a summary. Could not check for more",
    ],
  ])("says how often the context was compacted: %s", async (_, compaction, text) => {
    fakeApi(routes(detail({ ...securityScanComplete, compaction })));
    renderApp(page(id));
    await screen.findByRole("heading", { name: "Scan 1" });
    if (text === null) expect(screen.queryByText(/compact/i)).not.toBeInTheDocument();
    else expect(screen.getByText(text)).toBeInTheDocument();
  });

  it("a stream usage source shows the sub-agent note", async () => {
    fakeApi(routes(detail({ ...securityScanComplete, usageSource: "stream" })));
    renderApp(page(id));
    expect(await screen.findByText("Sub-agent tokens are missing: only the main agent's tokens were counted.")).toBeInTheDocument();
  });

  it("no sub-agent note for stats", async () => {
    fakeApi(routes(detail(securityScanComplete)));
    renderApp(page(id));
    await screen.findByRole("heading", { name: "Scan 1" });
    expect(screen.queryByText(/Sub-agent tokens/)).not.toBeInTheDocument();
  });

  it("the Git LFS and submodules line", async () => {
    fakeApi(routes(detail(securityScanComplete)));
    renderApp(page(id));
    expect(
      await screen.findByText("The scan read the platform's archive of this commit: Git LFS files and submodules are not in it."),
    ).toBeInTheDocument();
  });

  it("shows the skill line when the skill changed", async () => {
    fakeApi(routes(detail({ ...securityScanComplete, skillUpdated: true })));
    renderApp(page(id));
    expect(await screen.findByText("Skill updated: some findings may show as new")).toBeInTheDocument();
  });

  it("lists new and fixed findings with links", async () => {
    fakeApi(routes(detail(securityScanComplete)));
    renderApp(page(id, "&state=fixed"));
    const added = await screen.findByRole("region", { name: "New findings" });
    // A finding link drops scan and keeps the list filters.
    expect(within(added).getByRole("link", { name: /SQL built from a request value/ })).toHaveAttribute(
      "href",
      "/repos/main/acme/payments?tab=security&state=fixed&finding=7",
    );
    const fixed = screen.getByRole("region", { name: "Fixed findings" });
    expect(within(fixed).getByRole("link", { name: /A key in a test file/ })).toHaveAttribute("href", expect.stringContaining("finding=8"));
    expect(within(fixed).getByRole("link", { name: /A key in a test file/ }).getAttribute("href")).not.toContain("scan=");
  });

  it("Download result links to the SARIF file", async () => {
    fakeApi(routes(detail(securityScanComplete)));
    renderApp(page(id));
    const link = await screen.findByRole("link", { name: "Download result" });
    expect(link).toHaveAttribute("href", `${sec}/scans/${id}/sarif`);
    expect(link).toHaveAttribute("download");
  });

  it("no download once dropped", async () => {
    fakeApi(routes(detail({ ...securityScanComplete, hasSarif: false })));
    renderApp(page(id));
    await screen.findByRole("heading", { name: "Scan 1" });
    expect(screen.queryByRole("link", { name: "Download result" })).not.toBeInTheDocument();
  });

  it("shows the log as plain text", async () => {
    fakeApi(routes(detail(securityScanComplete, { log: "**x** <b>y</b>" })));
    const { container } = renderApp(page(id));
    expect(await screen.findByText("**x** <b>y</b>")).toBeInTheDocument();
    expect(container.querySelector("pre b, pre strong")).toBeNull();
  });

  it("Back keeps the findings filters and drops the scan", async () => {
    fakeApi(routes(detail(securityScanComplete)));
    renderApp(page(id, "&state=fixed&severity=high&rule=injection&q=sql"));
    const back = await screen.findByRole("link", { name: "Back to findings" });
    const url = new URL(back.getAttribute("href") ?? "", "http://x");
    expect(url.searchParams.get("scan")).toBeNull();
    expect(url.searchParams.get("finding")).toBeNull();
    expect(url.searchParams.get("tab")).toBe("security");
    for (const [k, v] of [["state", "fixed"], ["severity", "high"], ["rule", "injection"], ["q", "sql"]]) expect(url.searchParams.get(k)).toBe(v);
  });

  it("a finding in the address wins over a scan", async () => {
    fakeApi({
      ...routes(detail(securityScanComplete)),
      [`GET ${sec}/findings/7`]: { body: securityFindingOpen },
    });
    renderApp(`/repos/main/acme/payments?tab=security&scan=${id}&finding=7`);
    expect(await screen.findByRole("heading", { name: "SQL built from a request value" })).toBeInTheDocument();
    expect(screen.queryByRole("heading", { name: "Scan 1" })).not.toBeInTheDocument();
    // Back from the finding goes to the list, not to the scan.
    const back = screen.getByRole("link", { name: "Back to findings" });
    expect(back.getAttribute("href")).not.toContain("scan=");
  });

  it("opens a scan's page from a row of the list", async () => {
    fakeApi(routes(detail(securityScanComplete)));
    renderApp("/repos/main/acme/payments?tab=security");
    const user = userEvent.setup();
    await user.click(await screen.findByRole("link", { name: "1" }));
    expect(await screen.findByRole("heading", { name: "Scan 1" })).toBeInTheDocument();
  });
});

describe("Early results", () => {
  const injection: SecurityEarlyFindingView = {
    severity: "high",
    title: "SQL injection in the search filter",
    file: "internal/search/query.go",
    startLine: 88,
    description: "The filter joins <b>the text</b> into the SQL.",
    needsValidation: true,
  };
  const session: SecurityEarlyFindingView = {
    severity: "medium",
    title: "Session stays valid after a logout",
    file: "internal/auth/session.go",
    startLine: 41,
    description: "The logout does not end the session.",
    needsValidation: false,
  };
  const early = (...findings: SecurityEarlyFindingView[]) => ({ updatedAt: "2026-11-20T09:05:00Z", findings });
  const running = (extra: Partial<SecurityScanDetailView>) => detail(securityScanRunning, { log: "", new: [], fixed: [], ...extra });
  const runningPage = page(securityScanRunning.id);
  const card = () => screen.findByRole("region", { name: "Early results" });
  // What the page gets the next time it asks: change body, then ask again.
  const changing = (first: SecurityScanDetailView) => {
    const answer = { body: first };
    fakeApi({ ...routes(first), [`GET ${sec}/scans/${first.scan.id}`]: () => answer });
    const { client } = renderApp(runningPage);
    const ask = (next: SecurityScanDetailView) => {
      answer.body = next;
      return act(() => client.refetchQueries({ queryKey: ["security-scan"] }));
    };
    return ask;
  };

  it("shows the findings so far above the log", async () => {
    fakeApi(routes(running({ early: early(injection, session) })));
    renderApp(runningPage);
    const region = await card();
    expect(within(region).getByRole("heading", { name: "Early results" })).toBeInTheDocument();
    expect(within(region).getByText(/^Updated/)).toHaveTextContent(/^Updated .+ ago$/);
    expect(within(region).getByText("The scan is still running. This list can change until it ends.")).toBeInTheDocument();
    const [first, second, ...more] = within(region).getAllByRole("row");
    expect(more).toHaveLength(0);
    expect(within(first).getByText("High")).toBeInTheDocument();
    expect(within(first).getByRole("button", { name: injection.title })).toHaveAttribute("aria-expanded", "false");
    expect(within(first).getByText("Needs validation")).toBeInTheDocument();
    expect(within(first).getByText("internal/search/query.go:88")).toBeInTheDocument();
    expect(within(second).getByText("Medium")).toBeInTheDocument();
    expect(within(second).queryByText("Needs validation")).not.toBeInTheDocument();
    expect(within(region).queryByText("No findings so far.")).not.toBeInTheDocument();
    const log = screen.getByRole("region", { name: "Log" });
    expect(region.compareDocumentPosition(log) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  it("opens and closes a description, as plain text", async () => {
    fakeApi(routes(running({ early: early(injection, session) })));
    renderApp(runningPage);
    const region = await card();
    const user = userEvent.setup();
    const button = within(region).getByRole("button", { name: injection.title });
    expect(within(region).queryByText(injection.description)).not.toBeInTheDocument();
    await user.click(button);
    expect(button).toHaveAttribute("aria-expanded", "true");
    expect(within(region).getByText(injection.description)).toBeInTheDocument();
    expect(region.querySelector("b")).toBeNull();
    expect(within(region).queryByText(session.description)).not.toBeInTheDocument();
    await user.click(button);
    expect(button).toHaveAttribute("aria-expanded", "false");
    expect(within(region).queryByText(injection.description)).not.toBeInTheDocument();
  });

  it("shows a finding with no line or no file as the findings list does", async () => {
    fakeApi(routes(running({ early: early({ ...injection, startLine: 0 }, { ...session, file: "", startLine: 0 }) })));
    renderApp(runningPage);
    const [first, second] = within(await card()).getAllByRole("row");
    expect(within(first).getAllByRole("cell")[2]).toHaveTextContent(/^internal\/search\/query\.go$/);
    expect(within(second).getAllByRole("cell")[2]).toHaveTextContent(/^$/);
  });

  it("says when there are no findings so far", async () => {
    fakeApi(routes(running({ early: early() })));
    renderApp(runningPage);
    const region = await card();
    expect(within(region).getByText("No findings so far.")).toBeInTheDocument();
    expect(within(region).getByText("The scan is still running. This list can change until it ends.")).toBeInTheDocument();
    expect(within(region).queryByRole("table")).not.toBeInTheDocument();
  });

  // An older pod answers without the field.
  it.each([
    ["is null", { early: null }],
    ["is missing", {}],
  ])("shows no card when early %s", async (_, extra) => {
    fakeApi(routes(running(extra)));
    renderApp(runningPage);
    await screen.findByRole("heading", { name: "Scan 4" });
    expect(screen.queryByText("Early results")).not.toBeInTheDocument();
  });

  it("keeps an open row open when the list changes", async () => {
    const ask = changing(running({ early: early(injection, session) }));
    const user = userEvent.setup();
    await user.click(within(await card()).getByRole("button", { name: session.title }));
    // It is more severe now, so it moves to the top, and a new finding is under it.
    const added = { ...injection, severity: "critical" as const, title: "A key in the image", description: "The key is in a layer." };
    await ask(running({ early: early({ ...session, severity: "critical" }, added, injection) }));
    const region = await card();
    expect(await within(region).findByRole("button", { name: added.title })).toHaveAttribute("aria-expanded", "false");
    expect(within(region).getByRole("button", { name: session.title })).toHaveAttribute("aria-expanded", "true");
    expect(within(region).getByRole("button", { name: injection.title })).toHaveAttribute("aria-expanded", "false");
    expect(within(region).getByText(session.description)).toBeInTheDocument();
  });

  it("shows 2 findings with the same title and place", async () => {
    const error = vi.spyOn(console, "error").mockImplementation(() => undefined);
    fakeApi(routes(running({ early: early(injection, { ...injection, description: "The sort order too." }) })));
    renderApp(runningPage);
    const region = await card();
    const [, second] = within(region).getAllByRole("button", { name: injection.title });
    await userEvent.setup().click(second);
    expect(within(region).getByText("The sort order too.")).toBeInTheDocument();
    expect(within(region).queryByText(injection.description)).not.toBeInTheDocument();
    expect(error).not.toHaveBeenCalled();
  });

  it("moves the time on when the same update comes again", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(new Date("2026-11-20T09:07:00Z"));
    const same = running({ early: early(injection) });
    const ask = changing(same);
    expect(within(await card()).getByText(/^Updated/)).toHaveTextContent("Updated 2 min ago");
    vi.setSystemTime(new Date("2026-11-20T09:12:00Z"));
    await ask(same);
    await waitFor(() => expect(screen.getByText(/^Updated/)).toHaveTextContent("Updated 7 min ago"));
  });

  it("goes away when the scan ends", async () => {
    const ask = changing(running({ early: early(injection) }));
    await card();
    await ask(detail({ ...securityScanComplete, id: securityScanRunning.id }, { early: null }));
    await waitFor(() => expect(screen.queryByRole("region", { name: "Early results" })).not.toBeInTheDocument());
    expect(within(screen.getByRole("region", { name: "New findings" })).getByRole("link", { name: /SQL built from a request value/ })).toBeInTheDocument();
  });
});
