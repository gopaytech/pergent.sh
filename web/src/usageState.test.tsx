import { act, render, screen } from "@testing-library/react";
import { MemoryRouter, useNavigationType, useNavigate, useSearchParams } from "react-router";
import { describe, expect, it } from "vitest";

import { paths } from "./api";
import { datesPeriod, pageOf, periodProblem, useUsageState, utcToday } from "./usageState";

const views = ["repositories", "models"] as const;
type Api = ReturnType<typeof useUsageState<(typeof views)[number]>>;
let api: Api;

function Probe() {
  api = useUsageState(views, ["total", "name", "provider", "reviews", "cacheRead"], ["name", "provider"]);
  const [params] = useSearchParams();
  const nav = useNavigationType();
  const go = useNavigate();
  return (
    <>
      <pre data-testid="nav">{nav}</pre>
      <button onClick={() => go(-1)}>back</button>
      <pre data-testid="state">
        {JSON.stringify({ period: api.period, kinds: api.kinds, view: api.view, sort: api.sort, page: api.page, q: api.q })}
      </pre>
      <pre data-testid="url">{params.toString()}</pre>
    </>
  );
}

function setup(url = "/") {
  render(
    <MemoryRouter initialEntries={[url]}>
      <Probe />
    </MemoryRouter>,
  );
}
const state = () => JSON.parse(screen.getByTestId("state").textContent ?? "");
const url = () => screen.getByTestId("url").textContent;

describe("useUsageState reading", () => {
  it("has defaults with no parameters", () => {
    setup();
    expect(state()).toEqual({
      period: { days: 30 },
      kinds: ["in", "cacheRead", "cacheWrite", "out", "reasoning"],
      view: "repositories",
      sort: { key: "total", desc: true },
      page: 1,
      q: "",
    });
  });

  it.each([
    "days=45",
    "view=nope",
    "page=0",
    "page=x",
    "from=2026-12-01",
    "from=2026-12-15&to=2026-12-01",
    "from=2026-01-01&to=2026-04-01",
    "from=2026-02-30&to=2026-03-01",
  ])("reads %s as the defaults", (qs) => {
    setup(`/?${qs}`);
    const s = state();
    expect(s.period).toEqual({ days: 30 });
    expect(s.view).toBe("repositories");
    expect(s.page).toBe(1);
  });

  it("reads chosen dates", () => {
    setup("/?from=2026-12-01&to=2026-12-15");
    expect(state().period).toEqual({ from: "2026-12-01", to: "2026-12-15" });
  });

  it("drops a sort on a kind that is off", () => {
    setup("/?sort=cacheRead-desc&kinds=in,out");
    expect(state().sort).toEqual({ key: "total", desc: true });
  });
});

describe("useUsageState writing", () => {
  it("setPeriod swaps days and dates", () => {
    setup("/?days=7&page=2");
    act(() => api.setPeriod({ from: "2026-12-01", to: "2026-12-15" }));
    expect(url()).toBe("from=2026-12-01&to=2026-12-15");
    act(() => api.setPeriod({ days: 7 }));
    expect(url()).toBe("days=7");
    act(() => api.setPeriod({ days: 30 }));
    expect(url()).toBe("");
  });

  it("keeps the last kind on", () => {
    setup("/?kinds=out");
    act(() => api.toggleKind("out"));
    expect(url()).toBe("kinds=out");
  });

  it("toggles kinds in the fixed order and can turn all on", () => {
    setup();
    act(() => api.toggleKind("in"));
    expect(url()).toBe("kinds=cacheRead%2CcacheWrite%2Cout%2Creasoning");
    act(() => api.toggleKind("in"));
    expect(url()).toBe("");
    act(() => api.toggleKind("out"));
    act(() => api.allKinds());
    expect(url()).toBe("");
  });

  it("setView resets q, sort and page and keeps tab", () => {
    setup("/?page=3&q=pay&sort=name&tab=usage");
    act(() => api.setView("models"));
    expect(url()).toBe("tab=usage&view=models");
    act(() => api.setView("repositories"));
    expect(url()).toBe("tab=usage");
  });

  it("setView with the view already shown changes nothing", () => {
    setup("/?page=3&q=pay&sort=name&view=models");
    act(() => api.setView("models"));
    expect(url()).toBe("page=3&q=pay&sort=name&view=models");
    expect(screen.getByTestId("nav")).toHaveTextContent("POP");
  });

  it("setQ removes page", () => {
    setup("/?page=3");
    act(() => api.setQ("pay"));
    expect(url()).toBe("q=pay");
  });

  it.each([
    ["onSort", (a: Api) => a.onSort("name")],
    ["toggleKind", (a: Api) => a.toggleKind("in")],
    ["setPeriod", (a: Api) => a.setPeriod({ days: 7 })],
  ])("%s removes page", (_name, run) => {
    setup("/?page=3");
    act(() => run(api));
    expect(url()).not.toContain("page");
  });

  it("sorts a number column biggest first, name A to Z, and flips", () => {
    setup();
    act(() => api.onSort("reviews"));
    expect(state().sort).toEqual({ key: "reviews", desc: true });
    act(() => api.onSort("reviews"));
    expect(state().sort).toEqual({ key: "reviews", desc: false });
    act(() => api.onSort("name"));
    expect(state().sort).toEqual({ key: "name", desc: false });
    act(() => api.onSort("name"));
    expect(state().sort).toEqual({ key: "name", desc: true });
  });

  it("starts every text key A to Z, not only name", () => {
    setup();
    act(() => api.onSort("provider"));
    expect(state().sort).toEqual({ key: "provider", desc: false });
    act(() => api.onSort("provider"));
    expect(state().sort).toEqual({ key: "provider", desc: true });
  });

  it("setPage writes the page once and drops page 1", () => {
    setup();
    act(() => api.setPage(3));
    expect(url()).toBe("page=3");
    act(() => api.setPage(1));
    expect(url()).toBe("");
  });
});

describe("sort keys and history", () => {
  it("reads an unknown sort key as the default, a known one as is", () => {
    setup("/?sort=bogus");
    expect(state().sort).toEqual({ key: "total", desc: true });
  });

  it("keeps a known sort key", () => {
    setup("/?sort=name");
    expect(state().sort).toEqual({ key: "name", desc: false });
  });

  it("falls back when the sorted kind is turned off with toggleKind", () => {
    setup("/?sort=cacheRead-desc");
    expect(state().sort).toEqual({ key: "cacheRead", desc: true });
    act(() => api.toggleKind("cacheRead"));
    expect(state().sort).toEqual({ key: "total", desc: true });
  });

  it("setPeriod and setView push, the others replace", () => {
    setup();
    const nav = () => screen.getByTestId("nav").textContent;
    act(() => api.setPeriod({ days: 7 }));
    expect(nav()).toBe("PUSH");
    act(() => api.setQ("a"));
    expect(nav()).toBe("REPLACE");
    act(() => api.setView("models"));
    expect(nav()).toBe("PUSH");
    act(() => api.onSort("name"));
    expect(nav()).toBe("REPLACE");
    act(() => api.toggleKind("in"));
    expect(nav()).toBe("REPLACE");
    act(() => api.setPage(2));
    expect(nav()).toBe("REPLACE");
  });
});

describe("helpers", () => {
  it("datesPeriod is a period only for a whole right pair", () => {
    const today = "2026-12-17";
    expect(datesPeriod("2026-12-01", "2026-12-15", today)).toEqual({ from: "2026-12-01", to: "2026-12-15" });
    expect(datesPeriod("", "2026-12-15", today)).toBeNull();
    expect(datesPeriod("2026-12-0", "2026-12-15", today)).toBeNull();
    expect(datesPeriod("2026-12-15", "2026-12-01", today)).toBeNull();
    expect(datesPeriod("2026-12-01", "2026-12-18", today)).toBeNull();
    expect(datesPeriod("2026-09-01", "2026-12-01", today)).toBeNull();
  });

  it("utcToday reads the UTC day", () => {
    expect(utcToday(new Date("2026-12-18T01:00:00+07:00"))).toBe("2026-12-17");
  });

  it("periodProblem gives the texts", () => {
    const today = "2026-12-17";
    expect(periodProblem("2026-12-15", "2026-12-01", today)).toBe("From must be on or before To.");
    expect(periodProblem("2026-12-01", "2026-12-18", today)).toBe("To cannot be after today (UTC).");
    expect(periodProblem("2026-09-01", "2026-12-01", today)).toBe("Choose at most 90 days.");
    expect(periodProblem("2026-09-19", "2026-12-17", today)).toBe("");
    expect(periodProblem("2026-12-17", "2026-12-17", today)).toBe("");
    expect(periodProblem("2026-12-0", "2026-12-17", today)).toBe("");
  });

  it("pageOf holds the page", () => {
    const rows = Array.from({ length: 60 }, (_, i) => i + 1);
    const p = pageOf(rows, 40);
    expect([p.page, p.pages, p.from, p.to, p.rows.length]).toEqual([3, 3, 51, 60, 10]);
    expect(pageOf([], 5)).toEqual({ rows: [], page: 1, pages: 1, from: 0, to: 0 });
  });

  it("paths.usageRepo and paths.usage keep the filters", () => {
    expect(paths.usageRepo("main", "acme/payments", { period: { days: 90 }, kinds: ["in", "out"] })).toBe(
      "/admin/usage/main/acme/payments?days=90&kinds=in%2Cout",
    );
    const all = ["in", "cacheRead", "cacheWrite", "out", "reasoning"] as const;
    expect(paths.usageRepo("main", "acme/payments", { period: { days: 30 }, kinds: all })).toBe("/admin/usage/main/acme/payments");
    expect(paths.usage()).toBe("/admin/usage");
    expect(paths.usage({ period: { from: "2026-12-01", to: "2026-12-15" }, kinds: all })).toBe("/admin/usage?from=2026-12-01&to=2026-12-15");
  });
});
