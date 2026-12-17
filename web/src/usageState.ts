import { useSearchParams } from "react-router";

import type { SortState } from "./TableSort";
import { type Kind, KINDS, kindsParam, parseKinds } from "./usageKinds";

// UsagePeriod is the days a Usage page covers: the last 7, 30 or 90, or the
// days from one date to another (both in full, UTC, as YYYY-MM-DD).
export type UsagePeriod = { days: 7 | 30 | 90 } | { from: string; to: string };

export const DEFAULT_PERIOD: UsagePeriod = { days: 30 };
export const PAGE_SIZE = 25;
const MAX_DAYS = 90;
const DAY_MS = 24 * 60 * 60 * 1000;
const DESC = "-desc";

// utcToday is today as YYYY-MM-DD in UTC.
export function utcToday(now: Date = new Date()): string {
  return now.toISOString().slice(0, 10);
}

// dayNumber is the day as a count of days since 1970, or null when the text
// is not a real day as YYYY-MM-DD.
function dayNumber(s: string): number | null {
  if (!/^\d{4}-\d{2}-\d{2}$/.test(s)) return null;
  const ms = Date.parse(`${s}T00:00:00Z`);
  if (Number.isNaN(ms) || new Date(ms).toISOString().slice(0, 10) !== s) return null;
  return ms / DAY_MS;
}

// periodProblem says what is wrong with chosen dates, or "" when they are
// fine. A date that is not a whole real day is "" too: the fields are still
// being typed, so there is nothing to say yet. Same rules as the server.
export function periodProblem(from: string, to: string, today: string): string {
  const a = dayNumber(from);
  const b = dayNumber(to);
  const t = dayNumber(today);
  if (a === null || b === null || t === null) return "";
  if (a > b) return "From must be on or before To.";
  if (b > t) return "To cannot be after today (UTC).";
  if (b - a + 1 > MAX_DAYS) return "Choose at most 90 days.";
  return "";
}

// datesPeriod is the period of chosen dates, or null unless both are whole
// real days that pass every rule. The address and the date fields both use
// it, so they cannot differ.
export function datesPeriod(from: string, to: string, today: string): UsagePeriod | null {
  if (dayNumber(from) === null || dayNumber(to) === null || dayNumber(today) === null) return null;
  return periodProblem(from, to, today) === "" ? { from, to } : null;
}

// readPeriod reads the period from the address; anything wrong is the default.
function readPeriod(params: URLSearchParams): UsagePeriod {
  const dates = datesPeriod(params.get("from") ?? "", params.get("to") ?? "", utcToday());
  if (dates) return dates;
  const days = Number(params.get("days"));
  if (days === 7 || days === 90) return { days };
  return DEFAULT_PERIOD;
}

// periodParams is the period as address parameters, each left out at its default.
function periodParams(p: UsagePeriod): [string, string | undefined][] {
  if ("days" in p) return [["days", p.days === 30 ? undefined : String(p.days)]];
  return [["from", p.from], ["to", p.to]];
}

// UsageKeep is what a link to another Usage page carries.
export type UsageKeep = { period: UsagePeriod; kinds: readonly Kind[] };

// usageKeepQuery is the address query of a link that keeps the filters.
export function usageKeepQuery(keep?: UsageKeep): string {
  if (!keep) return "";
  const q = new URLSearchParams();
  for (const [k, v] of [...periodParams(keep.period), ["kinds", kindsParam(keep.kinds) ?? undefined] as [string, string | undefined]]) {
    if (v !== undefined) q.append(k, v);
  }
  const s = q.toString();
  return s ? `?${s}` : "";
}

// pageOf is one page of rows. The page is held between 1 and the last one;
// from and to count the rows shown, from 1 (0 and 0 with no rows).
export function pageOf<T>(rows: readonly T[], page: number, size: number = PAGE_SIZE) {
  const pages = Math.max(1, Math.ceil(rows.length / size));
  const p = Math.min(Math.max(1, Math.trunc(page) || 1), pages);
  const start = (p - 1) * size;
  const shown = rows.slice(start, start + size);
  return { rows: shown, page: p, pages, from: shown.length ? start + 1 : 0, to: start + shown.length };
}

export type UsageState<V extends string> = {
  period: UsagePeriod;
  setPeriod: (p: UsagePeriod) => void;
  kinds: Kind[];
  toggleKind: (k: Kind) => void;
  allKinds: () => void;
  view: V;
  setView: (v: V) => void;
  q: string;
  setQ: (q: string) => void;
  sort: SortState<string>;
  onSort: (key: string) => void;
  page: number;
  setPage: (p: number) => void;
  keep: UsageKeep;
};

const DEFAULT_SORT: SortState<string> = { key: "total", desc: true };

// useUsageState owns the filters of a Usage page in the address: period,
// kinds, view, search, sort and page. Each setter writes the address once,
// and one that changes the rows also resets the page in that write (two
// setSearchParams calls in one event lose the first). It leaves other
// parameters, such as a team page's tab, alone. With sortKeys, a sort key
// not in the list reads as the default sort. textKeys are the columns of text
// (usageTextKeys gives them): their first click sorts A to Z, where Total, a
// kind or a number column puts the biggest first.
export function useUsageState<V extends string>(
  views: readonly V[],
  sortKeys?: readonly string[],
  textKeys: readonly string[] = ["name"],
): UsageState<V> {
  const [params, setParams] = useSearchParams();

  const period = readPeriod(params);
  const kinds = parseKinds(params.get("kinds"));
  const rawView = params.get("view") as V | null;
  const view = rawView !== null && views.includes(rawView) ? rawView : views[0];
  const q = params.get("q") ?? "";
  const pageNo = Number(params.get("page"));
  const page = Number.isInteger(pageNo) && pageNo >= 1 ? pageNo : 1;

  const rawSort = params.get("sort") ?? "";
  const desc = rawSort.endsWith(DESC);
  const named = desc ? rawSort.slice(0, -DESC.length) : rawSort;
  const kindOff = KINDS.some((k) => k.key === named) && !kinds.includes(named as Kind);
  const unknownKey = sortKeys !== undefined && !sortKeys.includes(named);
  const sort: SortState<string> = rawSort === "" || named === "" || kindOff || unknownKey ? DEFAULT_SORT : { key: named, desc };

  // write changes a copy of the address and sets it once.
  const write = (change: (next: URLSearchParams) => void, push: boolean) =>
    setParams(
      (old) => {
        const next = new URLSearchParams(old);
        change(next);
        return next;
      },
      { replace: !push },
    );
  const setOrDrop = (next: URLSearchParams, name: string, v: string | null) => {
    if (v === null || v === "") next.delete(name);
    else next.set(name, v);
  };

  const setPeriod = (p: UsagePeriod) =>
    write((next) => {
      next.delete("days");
      next.delete("from");
      next.delete("to");
      for (const [k, v] of periodParams(p)) setOrDrop(next, k, v ?? null);
      next.delete("page");
    }, true);

  const setKinds = (on: readonly Kind[]) =>
    write((next) => {
      setOrDrop(next, "kinds", kindsParam(on));
      next.delete("page");
    }, false);

  const toggleKind = (k: Kind) => {
    const turnedOff = kinds.includes(k);
    if (turnedOff && kinds.length === 1) return;
    setKinds(KINDS.map((x) => x.key).filter((x) => (x === k ? !turnedOff : kinds.includes(x))));
  };

  // The view already shown changes nothing: no reset, no history entry.
  const setView = (v: V) => {
    if (v === view) return;
    write((next) => {
      setOrDrop(next, "view", v === views[0] ? null : v);
      next.delete("q");
      next.delete("sort");
      next.delete("page");
    }, true);
  };

  const setQ = (text: string) =>
    write((next) => {
      setOrDrop(next, "q", text);
      next.delete("page");
    }, false);

  // A number column starts with the biggest first; a text column A to Z.
  const onSort = (key: string) => {
    const nextDesc = key === sort.key ? !sort.desc : !textKeys.includes(key);
    write((next) => {
      if (key === DEFAULT_SORT.key && nextDesc === DEFAULT_SORT.desc) next.delete("sort");
      else next.set("sort", nextDesc ? key + DESC : key);
      next.delete("page");
    }, false);
  };

  const setPage = (p: number) =>
    write((next) => {
      setOrDrop(next, "page", p <= 1 ? null : String(p));
    }, false);

  return {
    period,
    setPeriod,
    kinds,
    toggleKind,
    allKinds: () => setKinds(KINDS.map((k) => k.key)),
    view,
    setView,
    q,
    setQ,
    sort,
    onSort,
    page,
    setPage,
    keep: { period, kinds },
  };
}
