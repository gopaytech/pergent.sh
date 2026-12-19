import { act, fireEvent, render, screen, within } from "@testing-library/react";
import { MemoryRouter, useLocation, useNavigate } from "react-router";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { tok } from "../test/fixtures";
import { useUsageState } from "../usageState";
import { type UsageColumn, UsageTable, usageSortKeys, usageTextKeys } from "./UsageTable";

type Row = { name: string; reviews: number; tokens: ReturnType<typeof tok> };

const columns: UsageColumn<Row>[] = [
  { key: "name", label: "Repository", value: (r) => r.name },
  { key: "reviews", label: "Reviews", value: (r) => r.reviews, num: true },
];
const keys = usageSortKeys(columns);

const row = (name: string, reviews: number, cacheRead: number, inn = 0): Row => ({
  name,
  reviews,
  tokens: tok(inn, 0, { cacheRead, cacheWrite: 0, reasoning: 0, unknown: 0 }),
});

function Table({ rows, empty }: { rows: Row[]; empty?: string }) {
  const state = useUsageState(["a"], keys);
  return (
    <UsageTable
      label="Repositories"
      rows={rows}
      rowKey={(r) => r.name}
      columns={columns}
      state={state}
      search={{ label: "Search repositories", placeholder: "Search", text: (r) => r.name }}
      note="a note"
      empty={empty}
    />
  );
}

function Back() {
  const navigate = useNavigate();
  return (
    <>
      <button onClick={() => navigate(-1)}>go back</button>
      <output>{useLocation().search}</output>
    </>
  );
}

const setup = (rows: Row[], url = "/") =>
  render(
    <MemoryRouter initialEntries={[url]}>
      <Table rows={rows} />
    </MemoryRouter>,
  );

const names = () =>
  screen
    .getAllByRole("row")
    .slice(1)
    .map((r) => r.querySelector("td")?.textContent);
const sortBy = (label: string) => within(screen.getByRole("group", { name: "Sort by" })).getByRole("button", { name: new RegExp(`^${label}`) });

const many = (n: number) => Array.from({ length: n }, (_, i) => row(`acme/r${String(i).padStart(4, "0")}`, i, i + 1));

beforeEach(() => vi.useFakeTimers());
afterEach(() => vi.useRealTimers());

describe("UsageTable", () => {
  it("has the columns, the kinds that are on, then Total, biggest total first", () => {
    setup([row("acme/small", 1, 10), row("acme/big", 2, 900)]);
    const heads = within(screen.getAllByRole("row")[0]).getAllByRole("columnheader");
    expect(heads.map((h) => h.textContent)).toEqual(["Repository", "Reviews", "Input", "Cache read", "Cache write", "Output", "Reasoning", "Total▼"]);
    expect(names()).toEqual(["acme/big", "acme/small"]);
    expect(screen.getByText("a note")).toBeInTheDocument();
  });

  it("sorts by the Sort by buttons, and flips on a second click", () => {
    setup([row("acme/a", 1, 10), row("acme/b", 2, 900), row("acme/c", 3, 50)], "/?kinds=cacheRead,out");
    const labels = within(screen.getByRole("group", { name: "Sort by" }))
      .getAllByRole("button")
      .map((b) => b.textContent);
    expect(labels).toEqual(["Total▼", "Cache read", "Output", "Reviews"]);
    expect(within(screen.getByRole("group", { name: "Sort by" })).queryByRole("button", { name: /^Input/ })).toBeNull();

    fireEvent.click(sortBy("Cache read"));
    expect(sortBy("Cache read")).toHaveAttribute("aria-pressed", "true");
    expect(screen.getByRole("columnheader", { name: /Cache read/ })).toHaveAttribute("aria-sort", "descending");
    expect(names()).toEqual(["acme/b", "acme/c", "acme/a"]);
    fireEvent.click(sortBy("Cache read"));
    expect(screen.getByRole("columnheader", { name: /Cache read/ })).toHaveAttribute("aria-sort", "ascending");
    expect(names()).toEqual(["acme/a", "acme/c", "acme/b"]);

    fireEvent.click(sortBy("Reviews"));
    expect(names()).toEqual(["acme/c", "acme/b", "acme/a"]);
  });

  it("has no Sort by button for a kind that is off", () => {
    setup([row("acme/a", 1, 10)], "/?kinds=in,out");
    expect(within(screen.getByRole("group", { name: "Sort by" })).queryByRole("button", { name: /^Cache read/ })).toBeNull();
  });

  it("orders by the sum of the kinds that are on", () => {
    // x has a big cache read, y a big input: the order flips with Cache read off.
    const rows = [row("acme/x", 1, 1000, 1), row("acme/y", 1, 1, 500)];
    const { unmount } = setup(rows);
    expect(names()).toEqual(["acme/x", "acme/y"]);
    unmount();
    setup(rows, "/?kinds=in,cacheWrite,out,reasoning");
    expect(names()).toEqual(["acme/y", "acme/x"]);
  });

  it("shows 25 rows a page with the range and Previous and Next", () => {
    setup(many(1000));
    expect(names()).toHaveLength(25);
    expect(screen.getByText("1-25 of 1,000")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Previous" })).toBeDisabled();
    fireEvent.click(screen.getByRole("button", { name: "Next" }));
    expect(screen.getByText("26-50 of 1,000")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Previous" })).toBeEnabled();
  });

  it("holds a page past the end in range", () => {
    setup(many(30), "/?page=40");
    expect(screen.getByText("26-30 of 30")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Previous" }));
    expect(screen.getByText("1-25 of 30")).toBeInTheDocument();
  });

  it("has no page control with 25 rows or fewer", () => {
    setup(many(25));
    expect(screen.queryByRole("button", { name: "Next" })).toBeNull();
    expect(screen.queryByText(/ of 25$/)).toBeNull();
  });

  it("searches after 300 ms, as plain text, and goes back to page 1", () => {
    setup([...many(60), row("main/acme/payments", 1, 5), row("main/acme/a(b\\", 1, 5)], "/?page=3");
    const box = screen.getByRole("searchbox", { name: "Search repositories" });
    fireEvent.change(box, { target: { value: "PAY" } });
    expect(screen.getByText("51-62 of 62")).toBeInTheDocument();
    act(() => void vi.advanceTimersByTime(300));
    expect(names()).toEqual(["main/acme/payments"]);
    expect(screen.queryByRole("button", { name: "Next" })).toBeNull();
    fireEvent.change(box, { target: { value: "a(b\\" } });
    act(() => void vi.advanceTimersByTime(300));
    expect(names()).toEqual(["main/acme/a(b\\"]);
  });

  it("follows the address when q changes from outside, and does not send the old text", () => {
    render(
      <MemoryRouter initialEntries={["/", "/?q=pay"]} initialIndex={1}>
        <Table rows={[row("main/acme/payments", 1, 5), row("main/acme/widgets", 1, 5)]} />
        <Back />
      </MemoryRouter>,
    );
    const box = screen.getByRole("searchbox");
    expect(box).toHaveValue("pay");
    expect(names()).toEqual(["main/acme/payments"]);
    fireEvent.click(screen.getByRole("button", { name: "go back" }));
    expect(box).toHaveValue("");
    act(() => void vi.advanceTimersByTime(600));
    expect(screen.getByRole("status")).toHaveTextContent("");
    expect(names()).toHaveLength(2);
  });

  it("says when nothing matches, and when there is no usage", () => {
    const { unmount } = setup(many(3));
    fireEvent.change(screen.getByRole("searchbox"), { target: { value: "zzz" } });
    act(() => void vi.advanceTimersByTime(300));
    expect(screen.getByText('Nothing matches "zzz".')).toBeInTheDocument();
    unmount();
    setup([]);
    expect(screen.getByText("No usage in this period.")).toBeInTheDocument();
  });

  it("says the page's own text when there are no rows", () => {
    render(
      <MemoryRouter>
        <Table rows={[]} empty="No repository used tokens in this period." />
      </MemoryRouter>,
    );
    expect(screen.getByText("No repository used tokens in this period.")).toBeInTheDocument();
    expect(screen.queryByText("No usage in this period.")).toBeNull();
  });

  it("lists the sort keys of the columns", () => {
    expect(keys).toEqual(["total", "in", "cacheRead", "cacheWrite", "out", "reasoning", "name", "reviews"]);
  });

  it("lists the text keys: the sortable columns that are not numbers", () => {
    const more: UsageColumn<Row>[] = [...columns, { key: "provider", label: "Provider", value: (r) => r.name }, { key: "models", label: "Models", value: (r) => r.name, sortable: false }];
    expect(usageTextKeys(more)).toEqual(["name", "provider"]);
  });
});
