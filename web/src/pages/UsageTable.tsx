import { type ReactElement, type ReactNode, useEffect, useRef, useState } from "react";

import { Button } from "@/components/ui/button";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { cn } from "@/lib/utils";

import type { UsageTokensView } from "../api";
import { compareRows, SortHeader } from "../TableSort";
import { count, SearchField } from "../ui";
import { type Kind, KINDS, sumKinds } from "../usageKinds";
import { PAGE_SIZE, pageOf, type UsageState } from "../usageState";
import { EmptyRow, num, UsageCard, usageTable } from "./usageParts";

// UsageColumn is a column before the kinds. value is what the column sorts
// by; cell is what it shows, when that is not the value as text. A column of
// numbers sets num. sortable is true unless it says false.
export type UsageColumn<T> = {
  key: string;
  label: string;
  value: (row: T) => string | number;
  cell?: (row: T) => ReactNode;
  num?: boolean;
  sortable?: boolean;
};

// TableState is the part of a page's UsageState the table reads, so a page with any views can pass its state.
export type TableState = Pick<UsageState<string>, "kinds" | "q" | "setQ" | "sort" | "onSort" | "page" | "setPage">;

const canSort = <T,>(c: UsageColumn<T>) => c.sortable !== false;

// usageSortKeys are the sort keys a table with these columns understands:
// Total, the 5 kinds and each column that can be sorted. A page gives them
// to useUsageState, so any other value in the address is the default sort.
export function usageSortKeys<T>(columns: readonly UsageColumn<T>[]): string[] {
  return ["total", ...KINDS.map((k) => k.key), ...columns.filter(canSort).map((c) => c.key)];
}

// usageTextKeys are the sort keys of the columns of text: each column that
// can be sorted and is not a number. A page gives them to useUsageState, so
// their first click sorts A to Z.
export function usageTextKeys<T>(columns: readonly UsageColumn<T>[]): string[] {
  return columns.filter((c) => canSort(c) && !c.num).map((c) => c.key);
}

const headCell = "bg-muted/40 text-muted-foreground h-10 px-3 text-left align-middle font-medium whitespace-nowrap";

// KindHeads are the heads of the kinds that are on, then Total. With sort
// and onSort each is a button that sorts the table.
export function KindHeads({
  kinds,
  sort,
  onSort,
}: {
  kinds: readonly Kind[];
  sort?: UsageState<string>["sort"];
  onSort?: (key: string) => void;
}) {
  const heads = [...KINDS.filter((k) => kinds.includes(k.key)).map((k) => ({ key: k.key as string, label: k.label })), { key: "total", label: "Total" }];
  return (
    <>
      {heads.map((h) =>
        sort && onSort ? (
          <SortHeader key={h.key} label={h.label} sortKey={h.key} sort={sort} onSort={onSort} num />
        ) : (
          <TableHead key={h.key} className={cn(headCell, "num text-right")}>
            {h.label}
          </TableHead>
        ),
      )}
    </>
  );
}

// KindCells are the cells under KindHeads: the kinds that are on, then the
// total of those kinds.
export function KindCells({ tokens, kinds }: { tokens: UsageTokensView; kinds: readonly Kind[] }) {
  return (
    <>
      {KINDS.filter((k) => kinds.includes(k.key)).map((k) => (
        <TableCell key={k.key} className={num}>
          {count(tokens[k.key])}
        </TableCell>
      ))}
      <TableCell className={cn(num, "font-semibold")}>{count(sumKinds(tokens, kinds))}</TableCell>
    </>
  );
}

// sortHeads gives the plain th cells of SortHeader the TableHead look.
const sortHeads =
  "bg-muted/40 [&_th]:text-muted-foreground [&_th]:h-10 [&_th]:px-3 [&_th]:text-left [&_th]:align-middle [&_th]:font-medium [&_th]:whitespace-nowrap [&_th.num]:text-right";

// UsageTable is a card with a table of usage: the given columns, the kinds
// that are on and Total. It has a search, a "Sort by" row, sortable heads and
// 25 rows a page. The search, sort and page live in state (the address). The
// typed text lives here and goes to state a moment after typing stops, so a
// page gives each table key={state.view} and another tab starts empty. empty
// is what it says with no rows at all.
export function UsageTable<T extends { tokens: UsageTokensView }>({
  label,
  rows,
  rowKey,
  columns,
  state,
  search,
  note,
  empty = "No usage in this period.",
}: {
  label: string;
  rows: readonly T[];
  rowKey: (row: T) => string;
  columns: readonly UsageColumn<T>[];
  state: TableState;
  search?: { label: string; placeholder: string; text: (row: T) => string };
  note?: ReactNode;
  empty?: string;
}): ReactElement {
  const { kinds, sort, onSort, q, setQ } = state;
  const [typed, setTyped] = useState(q);
  // lastSent is the search this table put in the address. A q that differs
  // came from outside (Back, Forward, a link): the box shows it, and a
  // pending send of the old text is dropped when typed changes.
  const lastSent = useRef(q);
  useEffect(() => {
    if (q === lastSent.current) return;
    lastSent.current = q;
    setTyped(q);
  }, [q]);
  useEffect(() => {
    const t = typed.trim();
    if (t === q) return;
    const timer = setTimeout(() => {
      lastSent.current = t;
      setQ(t);
    }, 300);
    return () => clearTimeout(timer);
  }, [typed, q, setQ]);

  const needle = q.toLowerCase();
  const matched = search && needle !== "" ? rows.filter((r) => search.text(r).toLowerCase().includes(needle)) : rows;

  const first = columns[0];
  const column = columns.find((c) => c.key === sort.key && canSort(c));
  const kind = KINDS.find((k) => k.key === sort.key && kinds.includes(k.key));
  const value = (r: T): string | number => {
    if (column) return column.value(r);
    if (kind) return r.tokens[kind.key];
    return sumKinds(r.tokens, kinds);
  };
  const name = (r: T) => String(first.value(r));
  const sorted = [...matched].sort((a, b) => compareRows(a, b, value, sort.desc, name));
  // The sort the table really uses: an unknown key is Total.
  const active = { key: column ? column.key : kind ? kind.key : "total", desc: sort.desc };

  const paged = pageOf(sorted, state.page);
  const sortButtons = [
    { key: "total", label: "Total", dot: "" },
    ...KINDS.filter((k) => kinds.includes(k.key)).map((k) => ({ key: k.key as string, label: k.label, dot: k.dot })),
    ...columns.filter((c) => c.num && canSort(c)).map((c) => ({ key: c.key, label: c.label, dot: "" })),
  ];

  return (
    <UsageCard label={label}>
      {rows.length === 0 ? (
        <EmptyRow>{empty}</EmptyRow>
      ) : (
        <>
          <div className="flex flex-wrap items-center justify-between gap-3 px-4 py-3">
            {search && <SearchField label={search.label} placeholder={search.placeholder} value={typed} onChange={setTyped} />}
            <div role="group" aria-label="Sort by" className="flex flex-wrap items-center gap-1.5">
              <span className="text-muted-foreground text-sm">Sort by</span>
              {sortButtons.map((b) => {
                const on = active.key === b.key;
                return (
                  <Button key={b.key} type="button" size="sm" variant={on ? "secondary" : "outline"} aria-pressed={on} onClick={() => onSort(b.key)}>
                    {b.dot && <i className={cn("size-2 rounded-full", b.dot)} aria-hidden="true" />}
                    {b.label}
                    {on && <span aria-hidden="true">{active.desc ? "▼" : "▲"}</span>}
                  </Button>
                );
              })}
            </div>
          </div>
          {matched.length === 0 ? (
            <EmptyRow>Nothing matches "{q}".</EmptyRow>
          ) : (
            <Table className={usageTable}>
              <TableHeader className={sortHeads}>
                <TableRow className="hover:bg-transparent">
                  {columns.map((c) =>
                    canSort(c) ? (
                      <SortHeader key={c.key} label={c.label} sortKey={c.key} sort={active} onSort={onSort} num={c.num} />
                    ) : (
                      <TableHead key={c.key} className={cn(c.num && "num text-right")}>
                        {c.label}
                      </TableHead>
                    ),
                  )}
                  <KindHeads kinds={kinds} sort={active} onSort={onSort} />
                </TableRow>
              </TableHeader>
              <TableBody>
                {paged.rows.map((r) => (
                  <TableRow key={rowKey(r)}>
                    {columns.map((c) => (
                      <TableCell key={c.key} className={cn(c.num && num)}>
                        {c.cell ? c.cell(r) : c.num && typeof c.value(r) === "number" ? count(c.value(r) as number) : c.value(r)}
                      </TableCell>
                    ))}
                    <KindCells tokens={r.tokens} kinds={kinds} />
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
          {matched.length > PAGE_SIZE && (
            <div className="flex items-center justify-between gap-3 border-t px-4 py-3 text-sm">
              <span className="text-muted-foreground">
                {paged.from.toLocaleString("en")}-{paged.to.toLocaleString("en")} of {matched.length.toLocaleString("en")}
              </span>
              <span className="flex gap-2">
                <Button type="button" size="sm" variant="outline" disabled={paged.page <= 1} onClick={() => state.setPage(paged.page - 1)}>
                  Previous
                </Button>
                <Button type="button" size="sm" variant="outline" disabled={paged.page >= paged.pages} onClick={() => state.setPage(paged.page + 1)}>
                  Next
                </Button>
              </span>
            </div>
          )}
          {note && <div className="text-muted-foreground border-t px-4 py-3 text-sm">{note}</div>}
        </>
      )}
    </UsageCard>
  );
}
