import { useEffect, useId, useRef, useState } from "react";

import { Input } from "@/components/ui/input";
import { NativeSelect } from "@/components/ui/native-select";

import { datesPeriod, periodProblem, type UsagePeriod, utcToday } from "../usageState";

const MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
const WEEKDAYS = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"];
const DAY_MS = 24 * 60 * 60 * 1000;
const CUSTOM = "custom";
// TYPING_MS is how long the dates must stay the same before they count as
// typed: the same wait as the table search.
const TYPING_MS = 300;

// dayText is a UTC day (YYYY-MM-DD) as "1 Dec", "1 Dec 2026" (long) or
// "Tue 1 Dec 2026" (weekday). The names are fixed, so the text is the same in
// every browser language.
export function dayText(day: string, form: "short" | "long" | "weekday" = "long"): string {
  const d = new Date(`${day}T00:00:00Z`);
  const short = `${d.getUTCDate()} ${MONTHS[d.getUTCMonth()]}`;
  if (form === "short") return short;
  const long = `${short} ${d.getUTCFullYear()}`;
  return form === "weekday" ? `${WEEKDAYS[d.getUTCDay()]} ${long}` : long;
}

// periodText is the period in words: "the last 30 days", "12 Dec 2026" for
// one day, "1 Dec to 15 Dec 2026", or "20 Dec 2026 to 5 Jan 2027" when the
// years differ.
export function periodText(p: UsagePeriod): string {
  if ("days" in p) return `the last ${p.days} days`;
  if (p.from === p.to) return dayText(p.from);
  const sameYear = p.from.slice(0, 4) === p.to.slice(0, 4);
  return `${dayText(p.from, sameYear ? "short" : "long")} to ${dayText(p.to)}`;
}

// periodDates is the first and the last day of a period, as YYYY-MM-DD.
function periodDates(p: UsagePeriod, today: string): { from: string; to: string } {
  if (!("days" in p)) return { from: p.from, to: p.to };
  const start = Date.parse(`${today}T00:00:00Z`) - (p.days - 1) * DAY_MS;
  return { from: new Date(start).toISOString().slice(0, 10), to: today };
}

// periodKey tells two periods apart.
const periodKey = (p: UsagePeriod) => ("days" in p ? String(p.days) : `${p.from}/${p.to}`);

// Draft is the dates in the fields while they are typed, for the period that
// was on the page when they were opened. done is true once the user is done
// with them: they left the field, pressed Enter or stopped typing. A new
// period from outside (the address, the Back button) drops it.
type Draft = { of: string; from: string; to: string; done: boolean };

// UsagePeriodSelect is the period menu of the Usage pages: the last 7, 30 or
// 90 days, or Custom dates. Custom dates shows From and To, filled with the
// period on the page. A date field sends a whole date after each typed part
// (typing 10 in the day of 15 Dec passes through 1 Dec), so the dates count
// only when the user is done: on leaving a field, on Enter, or 300 ms after
// the last change. Then a right pair calls onChange once, and a wrong one
// keeps the page as it is and says under the fields what is wrong.
export function UsagePeriodSelect({ period, onChange }: { period: UsagePeriod; onChange: (p: UsagePeriod) => void }) {
  const [draft, setDraft] = useState<Draft | null>(null);
  const problemId = useId();
  const today = utcToday();
  const key = periodKey(period);
  const open = draft !== null && draft.of === key ? draft : null;
  const custom = open !== null || !("days" in period);
  const dates = open ?? periodDates(period, today);
  const typing = open !== null && !open.done;
  const problem = custom && !typing ? periodProblem(dates.from, dates.to, today) : "";

  // finish marks the typed dates done and loads a right pair that differs
  // from the period on the page. Dates already done do nothing, so a blur
  // after the wait does not load them twice.
  const finish = () => {
    if (!typing) return;
    setDraft({ ...open, done: true });
    const next = datesPeriod(open.from, open.to, today);
    if (next && periodKey(next) !== key) onChange(next);
  };

  // A change of the dates starts the wait again, so only the last one
  // finishes them. Other renders of the page leave the wait alone; latest
  // gives the timer the finish of the newest render.
  const latest = useRef(finish);
  useEffect(() => {
    latest.current = finish;
  });
  useEffect(() => {
    if (!typing) return;
    const timer = setTimeout(() => latest.current(), TYPING_MS);
    return () => clearTimeout(timer);
  }, [typing, dates.from, dates.to]);

  const pick = (value: string) => {
    if (value === CUSTOM) {
      setDraft({ of: key, ...periodDates(period, today), done: true });
      return;
    }
    // Back from Custom dates to the period on the page only closes the fields.
    setDraft(null);
    if (value !== key) onChange({ days: Number(value) as 7 | 30 | 90 });
  };

  const edit = (from: string, to: string) => setDraft({ of: key, from, to, done: false });

  const dateField = (label: "From" | "To", value: string, set: (v: string) => void) => (
    <label className="flex items-center gap-1.5 text-sm">
      {label}
      <Input
        type="date"
        className="w-auto"
        value={value}
        max={today}
        aria-invalid={problem !== "" || undefined}
        aria-describedby={problem ? problemId : undefined}
        onChange={(e) => set(e.target.value)}
        onBlur={finish}
        onKeyDown={(e) => {
          if (e.key === "Enter") finish();
        }}
      />
    </label>
  );

  return (
    <div className="flex flex-col items-end gap-1">
      <div className="flex flex-wrap items-center justify-end gap-2">
        <NativeSelect
          aria-label="Period"
          className="w-40"
          value={custom ? CUSTOM : String("days" in period ? period.days : "")}
          onChange={(e) => pick(e.target.value)}
        >
          <option value="7">Last 7 days</option>
          <option value="30">Last 30 days</option>
          <option value="90">Last 90 days</option>
          <option value={CUSTOM}>Custom dates</option>
        </NativeSelect>
        {custom && (
          <>
            {dateField("From", dates.from, (v) => edit(v, dates.to))}
            {dateField("To", dates.to, (v) => edit(dates.from, v))}
          </>
        )}
      </div>
      {problem && (
        <p id={problemId} role="alert" className="text-bad text-sm">
          {problem}
        </p>
      )}
    </div>
  );
}
