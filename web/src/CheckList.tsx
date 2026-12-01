import { useState, type ReactNode } from "react";

import { ChevronRight } from "lucide-react";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";

// Noun names what the list holds, in lower case: { one: "skill", many: "skills" }.
export type Noun = { one: string; many: string };

const cap = (s: string) => s.charAt(0).toUpperCase() + s.slice(1);

// CheckList is a list of items to enable. The enabled items are pinned on top,
// where a search never hides them; below are a search and the items not
// enabled. Ticking an item moves it up, unticking moves it back. A row opens
// (a <details>) to its detail when there is one, else it is a plain line.
// The list keeps the order of items, and so does onChange.
export default function CheckList<T>({
  items,
  nameOf,
  selected,
  disabled,
  onChange,
  noun,
  placeholder,
  matches,
  summary,
  detail,
  rowData,
}: {
  items: T[];
  nameOf: (t: T) => string;
  selected: string[];
  disabled: boolean;
  onChange: (names: string[]) => void;
  noun: Noun;
  placeholder: string;
  matches: (t: T, q: string) => boolean;
  summary: (t: T) => ReactNode;
  detail?: (t: T) => ReactNode;
  // rowData adds data-* attributes to a row, such as { "data-built-in": name }.
  rowData?: (t: T) => Record<string, string>;
}) {
  const [search, setSearch] = useState("");
  const q = search.trim().toLowerCase();
  const on = items.filter((t) => selected.includes(nameOf(t)));
  const rest = items.filter((t) => !selected.includes(nameOf(t)) && (q === "" || matches(t, q)));
  const toggle = (name: string, tick: boolean) =>
    onChange(items.map(nameOf).filter((n) => (n === name ? tick : selected.includes(n))));
  const row = (t: T) => {
    const name = nameOf(t);
    return (
      <li key={name} className="flex items-start gap-2.5 border-b px-4 py-2.5 text-sm last:border-b-0" {...rowData?.(t)} aria-label={name}>
        <input
          type="checkbox"
          className="accent-primary mt-0.5 size-4 shrink-0"
          aria-label={`${cap(noun.one)} ${name}`}
          checked={selected.includes(name)}
          disabled={disabled}
          onChange={(e) => toggle(name, e.target.checked)}
        />
        {detail ? (
          <details className="group min-w-0 grow">
            <summary className="flex cursor-pointer list-none items-center gap-2.5 [&::-webkit-details-marker]:hidden">
              <ChevronRight className="text-muted-foreground size-4 shrink-0 transition-transform group-open:rotate-90" aria-hidden="true" />
              <b className="font-semibold">{name}</b>
              {summary(t)}
            </summary>
            <div className="mt-2">{detail(t)}</div>
          </details>
        ) : (
          <div className="flex min-w-0 grow items-center gap-2.5">
            <b className="font-semibold">{name}</b>
            {summary(t)}
          </div>
        )}
      </li>
    );
  };
  return (
    <div role="group" aria-label={`Enable ${noun.many}`}>
      <div className="flex items-center gap-2.5 border-b px-4 py-2.5">
        <h3 className="text-muted-foreground grow text-[13px] font-semibold">Enabled ({on.length})</h3>
        <span className="text-muted-foreground text-sm whitespace-nowrap">
          {on.length} of {items.length} enabled
        </span>
        <Button type="button" variant="outline" size="sm" disabled={disabled || on.length === 0} onClick={() => onChange([])}>
          Select none
        </Button>
      </div>
      <ul className="max-h-90 overflow-y-auto border-b empty:hidden" aria-label={`Enabled ${noun.many}`}>
        {on.map(row)}
      </ul>
      {on.length === 0 && <div className="text-muted-foreground border-b px-4 py-2.5 text-sm">No {noun.one} is enabled.</div>}
      <div className="border-b px-4 py-2.5">
        <Input type="search" aria-label={`Search ${noun.many}`} placeholder={placeholder} value={search} onChange={(e) => setSearch(e.target.value)} />
      </div>
      {rest.length === 0 ? (
        <div className="text-muted-foreground px-4 py-2.5 text-sm">{q === "" ? `Every ${noun.one} is enabled.` : `No other ${noun.one} matches.`}</div>
      ) : (
        <ul className="max-h-90 overflow-y-auto" aria-label={`${cap(noun.many)} not enabled`}>
          {rest.map(row)}
        </ul>
      )}
    </div>
  );
}
