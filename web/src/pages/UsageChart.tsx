import { type KeyboardEvent, useState } from "react";

import { Button } from "@/components/ui/button";
import { Card, CardHeader, CardTitle } from "@/components/ui/card";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { cn } from "@/lib/utils";

import type { UsageDayView } from "../api";
import { count } from "../ui";
import { type Kind, KINDS, sumKinds } from "../usageKinds";
import { utcToday } from "../usageState";
import { dayText } from "./UsagePeriodSelect";
import { EmptyRow, num, usageTable } from "./usageParts";

// The chart is drawn in a 1000 x 200 box that stretches to the card's width.
// Its height is 200 px on the page too (h-50), so one unit up is one pixel:
// GAP is a real 2 px between the stacked parts of a day.
const W = 1000;
const H = 200;
const GAP = 2;
// MAX_BAR keeps a column from growing wider than this when there are few days.
const MAX_BAR = 60;

// niceTop is the top of the axis: a round number at or above the busiest day.
// Its half is a whole number too, so the middle label never shows a fraction.
function niceTop(peak: number): number {
  const p = Math.max(peak, 2);
  const step = 10 ** Math.floor(Math.log10(p));
  return [1, 2, 4, 6, 8, 10].map((m) => m * step).find((t) => t >= p) ?? 10 * step;
}

// UsageChart is the tokens of each day of the period as a stacked column of
// the kinds that are on, in the fixed kind order from the bottom, each in its
// own colour. The line above it shows the day under the pointer, or the day
// the arrow keys moved to; Show as table swaps it for the exact numbers.
export function UsageChart({ daily, kinds }: { daily: UsageDayView[]; kinds: readonly Kind[] }) {
  const [asTable, setAsTable] = useState(false);
  const on = KINDS.filter((k) => kinds.includes(k.key));
  const totals = daily.map((d) => sumKinds(d.tokens, kinds));
  // empty: the period has no usage at all. none: it has usage, but none of
  // the kinds that are on, so the chart would be blank (the table still has
  // its days, all zero).
  const empty = daily.every((d) => d.tokens.total === 0);
  const none = totals.every((t) => t === 0);
  const today = utcToday();
  // dayName marks the day that is still going on.
  const dayName = (day: string, form: "long" | "weekday") => dayText(day, form) + (day === today ? " (today so far)" : "");

  return (
    <Card role="region" aria-label="Tokens per day" className="gap-0 overflow-hidden py-0">
      <CardHeader className="flex items-center justify-between py-3">
        <CardTitle>Tokens per day</CardTitle>
        {!empty && (
          <Button variant="outline" size="sm" onClick={() => setAsTable((t) => !t)}>
            {asTable ? "Show as chart" : "Show as table"}
          </Button>
        )}
      </CardHeader>
      {empty ? (
        <div className="border-t">
          <EmptyRow>No usage in this period.</EmptyRow>
        </div>
      ) : asTable ? (
        <div className="max-h-90 overflow-auto border-t">
          <Table className={usageTable}>
            <TableHeader className="bg-muted/40">
              <TableRow className="hover:bg-transparent">
                <TableHead>Day (UTC)</TableHead>
                {on.map((k) => (
                  <TableHead key={k.key} className={num}>
                    {k.label}
                  </TableHead>
                ))}
                <TableHead className={num}>Total</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {daily
                .map((d, i) => ({ d, total: totals[i] }))
                .reverse()
                .map(({ d, total }) => (
                  <TableRow key={d.day}>
                    <TableCell>{dayName(d.day, "long")}</TableCell>
                    {on.map((k) => (
                      <TableCell key={k.key} className={num}>
                        {count(d.tokens[k.key])}
                      </TableCell>
                    ))}
                    <TableCell className={cn(num, "font-semibold")}>{count(total)}</TableCell>
                  </TableRow>
                ))}
            </TableBody>
          </Table>
        </div>
      ) : none ? (
        <div className="border-t">
          <EmptyRow>No tokens of the kinds that are on in this period.</EmptyRow>
        </div>
      ) : (
        <Plot daily={daily} kinds={kinds} totals={totals} today={today} dayName={dayName} />
      )}
    </Card>
  );
}

// Plot is the chart itself: the line above, the y axis, the columns and the
// x axis. The axis text is HTML beside the SVG, so it does not stretch with it.
function Plot({
  daily,
  kinds,
  totals,
  today,
  dayName,
}: {
  daily: UsageDayView[];
  kinds: readonly Kind[];
  totals: number[];
  today: string;
  dayName: (day: string, form: "long" | "weekday") => string;
}) {
  const [picked, setPicked] = useState<string | null>(null);
  const at = daily.findIndex((d) => d.day === picked);
  const day = at >= 0 ? daily[at] : null;
  const on = KINDS.filter((k) => kinds.includes(k.key));
  const top = niceTop(Math.max(...totals));
  const n = daily.length;
  const bw = W / n;
  const gapX = Math.max(Math.min(4, bw * 0.2), bw - MAX_BAR);
  const last = daily[n - 1].day;

  // Left and Right move one day, Home and End to the ends. With no day
  // picked yet, the move starts after the last day.
  const onKey = (e: KeyboardEvent) => {
    const from = at >= 0 ? at : n;
    const to = { ArrowLeft: Math.max(0, from - 1), ArrowRight: Math.min(n - 1, from + 1), Home: 0, End: n - 1 }[e.key];
    if (to === undefined) return;
    e.preventDefault();
    setPicked(daily[to].day);
  };

  const xLabels = [daily[0].day, ...(n > 2 ? [daily[Math.floor(n / 2)].day] : []), ...(n > 1 ? [last] : [])];

  return (
    <div className="border-t px-4 pt-2 pb-4">
      <div aria-live="polite" aria-atomic="true" className="flex min-h-10 flex-wrap items-center gap-x-4 gap-y-0.5 text-sm tabular-nums">
        {day ? (
          <>
            <b className="font-semibold">{dayName(day.day, "weekday")}</b>
            <b className="font-semibold">{count(totals[at])} tokens</b>
            {on.map((k) => (
              <span key={k.key} className="flex items-center gap-1.5">
                <span aria-hidden="true" className={cn("size-2.5 rounded-[3px]", k.dot)} />
                {k.label} {count(day.tokens[k.key])}
              </span>
            ))}
          </>
        ) : (
          <span className="text-muted-foreground">Point at a day to see its numbers.</span>
        )}
      </div>
      <div
        role="group"
        tabIndex={0}
        aria-label="Tokens per day. Use Left and Right to move between days."
        onKeyDown={onKey}
        className="focus-visible:ring-ring/50 mt-2 rounded-md outline-none focus-visible:ring-[3px]"
      >
        <div className="flex">
          <div className="text-muted-foreground relative h-50 w-12 shrink-0 text-xs tabular-nums">
            <span className="absolute top-0 right-2 -translate-y-1/2">{count(top)}</span>
            <span className="absolute top-1/2 right-2 -translate-y-1/2">{count(top / 2)}</span>
            <span className="absolute right-2 bottom-0 translate-y-1/2">0</span>
          </div>
          <svg viewBox={`0 0 ${W} ${H}`} preserveAspectRatio="none" aria-hidden="true" className="block h-50 min-w-0 flex-1 overflow-visible">
            {[0, H / 2, H].map((y) => (
              <line key={y} x1={0} x2={W} y1={y} y2={y} className="stroke-border" vectorEffect="non-scaling-stroke" />
            ))}
            {daily.map((d, i) => (
              <Day key={d.day} d={d} x={i * bw} bw={bw} gapX={gapX} top={top} kinds={kinds} picked={d.day === picked} onPick={setPicked} />
            ))}
          </svg>
        </div>
        <div className="text-muted-foreground ml-12 flex justify-between pt-1 text-xs">
          {xLabels.map((l) => (
            <span key={l}>{l === last && l === today ? "today so far" : dayText(l, "short")}</span>
          ))}
        </div>
      </div>
    </div>
  );
}

// Day is one column: a part for each kind that is on and has tokens, from
// the bottom, with a gap above each part but the top one. A clear rect the
// full height of the day takes the pointer and marks the picked day.
function Day({
  d,
  x,
  bw,
  gapX,
  top,
  kinds,
  picked,
  onPick,
}: {
  d: UsageDayView;
  x: number;
  bw: number;
  gapX: number;
  top: number;
  kinds: readonly Kind[];
  picked: boolean;
  onPick: (day: string) => void;
}) {
  const parts = KINDS.filter((k) => kinds.includes(k.key) && d.tokens[k.key] > 0);
  let base = H;
  return (
    <>
      <g data-parts={d.day}>
        {parts.map((k, i) => {
          const h = (d.tokens[k.key] / top) * H;
          const y = base - h;
          base = y;
          const gap = i < parts.length - 1 && h > 2 * GAP ? GAP : 0;
          return <rect key={k.key} className={k.fill} x={x + gapX / 2} y={y + gap} width={bw - gapX} height={h - gap} />;
        })}
      </g>
      <rect
        data-day={d.day}
        className="fill-foreground"
        fillOpacity={picked ? 0.08 : 0}
        x={x}
        y={0}
        width={bw}
        height={H}
        onPointerOver={() => onPick(d.day)}
      />
    </>
  );
}
