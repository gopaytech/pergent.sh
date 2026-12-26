import type { ReactNode } from "react";

import { Button } from "@/components/ui/button";
import { Card, CardHeader, CardTitle } from "@/components/ui/card";
import { cn } from "@/lib/utils";

import { paths, type UsageTokensView } from "../api";
import { count } from "../ui";
import { type Kind, sumKinds } from "../usageKinds";
import type { UsagePeriod } from "../usageState";

// dash stands for a number that doesn't exist, such as the median of no reviews.
export const dash = "—";

// total, prompt and output are the numbers the server adds up: every token
// counts the same. prompt is input, cache read and cache write; output is
// output and reasoning; total is both.
export const total = (t: UsageTokensView) => t.total;
export const prompt = (t: UsageTokensView) => t.prompt;
export const output = (t: UsageTokensView) => t.output;

// reviewsText says "1 review" or "7,282 reviews", with commas in English.
export const reviewsText = (n: number) => `${n.toLocaleString("en")} ${n === 1 ? "review" : "reviews"}`;

// skillRunsText says "1 skill run" or "1,200 skill runs": what unknown counts is
// the runs of a skill, so a review of two skills is two of them.
export const skillRunsText = (n: number) => `${n.toLocaleString("en")} ${n === 1 ? "skill run" : "skill runs"}`;

// cachedPercent is the share of the prompt read from the cache, as a whole
// percent. It is a dash when there is no prompt, or when unknown skill runs
// left cache and reasoning with nothing reported (a 0% would be a guess).
export function cachedPercent(t: UsageTokensView): string {
  if (t.prompt === 0) return dash;
  if (t.unknown > 0 && t.cacheRead + t.cacheWrite + t.reasoning === 0) return dash;
  return `${Math.round((t.cacheRead / t.prompt) * 100)}%`;
}

// unknownText says how many skill runs reported no cache or reasoning.
const unknownText = (n: number) => `unknown for ${skillRunsText(n)}`;

// partsText is the 5 parts a total adds up, and how many skill runs reported
// no cache or reasoning (unknown).
export function partsText(t: UsageTokensView): string {
  const parts = [
    `input ${count(t.in)}`,
    `cache read ${count(t.cacheRead)}`,
    `cache write ${count(t.cacheWrite)}`,
    `output ${count(t.out)}`,
    `reasoning ${count(t.reasoning)}`,
  ];
  if (t.unknown > 0) parts.push(unknownText(t.unknown));
  return parts.join(" · ");
}

// TokenTable is a run's tokens: the total, then the prompt and the output,
// each followed by the parts it adds up. The unknown runs end the prompt's
// parts, where the missing cache would have been.
export function TokenTable({ tokens }: { tokens: UsageTokensView }) {
  // A part is muted and set in under the sum it adds to.
  const row = (k: string, v: number, part = false) => (
    <tr className={part ? "text-muted-foreground" : undefined}>
      <th scope="row" className={cn("py-0.5 text-left", part ? "pl-3 font-normal" : "font-medium")}>
        {k}
      </th>
      <td className="py-0.5 text-right">{count(v)}</td>
    </tr>
  );
  return (
    <div className="flex flex-col gap-1">
      <div className="text-xl leading-tight font-semibold tabular-nums">{count(total(tokens))}</div>
      <table aria-label="Tokens" className="w-full max-w-72 text-sm tabular-nums">
        <tbody>
          {row("Prompt", prompt(tokens))}
          {row("cache read", tokens.cacheRead, true)}
          {row("cache write", tokens.cacheWrite, true)}
          {row("input", tokens.in, true)}
          {tokens.unknown > 0 && (
            <tr className="text-muted-foreground">
              <td colSpan={2} className="py-0.5 pl-3">
                {unknownText(tokens.unknown)}
              </td>
            </tr>
          )}
          {row("Output", output(tokens))}
          {row("output", tokens.out, true)}
          {row("reasoning", tokens.reasoning, true)}
        </tbody>
      </table>
    </div>
  );
}

// DownloadLink is a plain download link to the CSV of a period, of one
// repository when instance and project are set: a GET on the same origin
// sends the session cookie, and it needs no CSRF token. The file always
// holds all 5 kinds, whatever kinds are on. inline is a small text link, for
// a table row: its name says whose result it is, so two rows do not share
// one name.
export function DownloadLink({ period, instance, project, inline }: { period: UsagePeriod; instance?: string; project?: string; inline?: boolean }) {
  const href = paths.apiUsageCSV(period, instance, project);
  if (inline) {
    return (
      <a
        className="text-primary text-xs hover:underline"
        href={href}
        download
        aria-label={instance && project ? `Download result of ${instance}/${project}` : undefined}
      >
        Download result
      </a>
    );
  }
  return (
    <Button asChild variant="outline">
      <a href={href} download>
        Download result
      </a>
    </Button>
  );
}

// num is a column of numbers: right-aligned, every digit the same width.
export const num = "text-right tabular-nums";

// usageTable is a usage card's table: the first and last columns line up
// with the card's title, and the first column's names stay on one line (the
// table scrolls sideways on a phone instead).
export const usageTable = "[&_tr>*:first-child]:pl-4 [&_tr>*:last-child]:pr-4 [&_td:first-child]:whitespace-nowrap";

// UsageCard is a card of the Usage pages: its title, then its table or its
// empty line under a line of its own.
export function UsageCard({ label, title, children }: { label: string; title?: string; children: ReactNode }) {
  return (
    <Card role="region" aria-label={label} className="gap-0 overflow-hidden py-0">
      <CardHeader className="py-3">
        <CardTitle>{title ?? label}</CardTitle>
      </CardHeader>
      <div className="border-t">{children}</div>
    </Card>
  );
}

// sourceText is a usage's tokens split by whose key paid.
export const sourceText = (global: number, team: number) => `Tokens on global keys: ${count(global)} · on team keys: ${count(team)}`;

// testsText says how much of the total the Tests of knowledge sources used, in
// the kinds that are on, or "" when none ran. unknown counts the Tests whose
// provider did not report all of their usage: what they did report is in the
// number, so the real one is higher.
export function testsText(tests: UsageTokensView, kinds: readonly Kind[]): string {
  const known = `${count(sumKinds(tests, kinds))} of these tokens`;
  const unknown = `unknown for ${tests.unknown.toLocaleString("en")} ${tests.unknown === 1 ? "test" : "tests"}`;
  if (tests.unknown > 0) return `Knowledge base tests: ${tests.total > 0 ? `at least ${known} · some usage ${unknown}` : unknown}`;
  return tests.total > 0 ? `Knowledge base tests: ${known}` : "";
}

// TestsLine is testsText as a line of the Totals card.
export function TestsLine({ tests, kinds }: { tests: UsageTokensView; kinds: readonly Kind[] }) {
  const text = testsText(tests, kinds);
  return text === "" ? null : <p className="text-muted-foreground text-sm">{text}</p>;
}

// TokensTotal is a total that can be reached with Tab: its name is the total
// and the 5 parts it adds up (a title shows them on hover).
export function TokensTotal({ tokens }: { tokens: UsageTokensView }) {
  const parts = partsText(tokens);
  return (
    <span
      role="group"
      tabIndex={0}
      title={parts}
      aria-label={`${count(total(tokens))} total: ${parts}`}
      className="focus-visible:ring-ring/50 rounded-sm font-semibold outline-none focus-visible:ring-[3px]"
    >
      {count(total(tokens))}
    </span>
  );
}

export function EmptyRow({ children }: { children: ReactNode }) {
  return <div className="text-muted-foreground px-4 py-6 text-sm">{children}</div>;
}
