// The calls of a knowledge base lookup, in a Test and on a review's page: what
// a model asked of the sources, and what became of it. The arguments, the names
// and the reasons come from a model or a server: they are shown as text only.
import { Badge } from "@/components/ui/badge";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";

import { safeHref, type RunKnowledgeCallView, type UsageTokensView } from "./api";
import { ExternalLink, type Tone } from "./ui";

const results: [string, string, Tone][] = [
  ["read", "Read", "ok"],
  ["searched", "Used to search", "grey"],
  ["failed", "Failed", "bad"],
  ["dropped", "Dropped: the review inputs are too large", "warn"],
  // Only in runs of v0.38.0.
  ["off", "off for this repository", "warn"],
  ["over_limit", "over the limit", "warn"],
  ["ignored", "ignored", "grey"],
];

// resultText is what became of a call, in the words people read.
export function resultText(result: string): string {
  return results.find(([stored]) => stored === result)?.[1] ?? result;
}

// ResultBadge is resultText in the tone of the result. It wraps: one of the
// texts is long.
export function ResultBadge({ result }: { result: string }) {
  return (
    <Badge variant={results.find(([stored]) => stored === result)?.[2] ?? "grey"} className="whitespace-normal">
      {resultText(result)}
    </Badge>
  );
}

// lookupTokens is what a lookup used, or "" when that is not known here.
// missing says that the provider reported no usage for a request: the number is
// then too low.
export function lookupTokens(tokens: UsageTokensView | null, missing: boolean): string {
  if (tokens === null) return "";
  const used = `${tokens.total.toLocaleString("en-US")} tokens`;
  if (!missing) return used;
  return tokens.total === 0
    ? "The provider reported no usage"
    : `at least ${used} · The provider reported no usage for some requests`;
}

// In a narrow box the table is a list: each cell is a line of its row. The box
// counts and not the screen, because a Test sits deep in a form.
const head = "h-auto py-2 whitespace-normal first:pl-4 last:pr-4";
const cell = "align-top wrap-anywhere first:pl-4 last:pr-4 @max-xl:block @max-xl:px-4 @max-xl:py-0.5";
const muted = "text-muted-foreground";

// KnowledgeCalls is the table of the calls, in the order in which they were made.
export function KnowledgeCalls({ calls }: { calls: RunKnowledgeCallView[] }) {
  return (
    <div className="@container">
      <Table aria-label="Calls" className="@max-xl:block @xl:table-fixed">
        <TableHeader className="@max-xl:sr-only">
          <TableRow>
            <TableHead className={`${head} w-[22%]`}>Source and tool</TableHead>
            <TableHead className={`${head} w-[32%]`}>Asked for</TableHead>
            <TableHead className={`${head} w-[28%]`}>Result</TableHead>
            <TableHead className={head}>Characters</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody className="@max-xl:block">
          {calls.map((c, i) => (
            <CallRow key={i} call={c} />
          ))}
        </TableBody>
      </Table>
    </div>
  );
}

function CallRow({ call }: { call: RunKnowledgeCallView }) {
  // Of a doc that was handed over, the reason is the model's. Else it is what
  // went wrong.
  const chosen = call.result === "read" || call.result === "dropped";
  const reason = call.reason !== "" && chosen ? `Why: ${call.reason}` : call.reason;
  return (
    <TableRow className="@max-xl:block @max-xl:py-2">
      <TableCell className={cell}>
        {call.source === "" ? <span className={muted}>no source</span> : `${call.source} · ${call.tool}`}
      </TableCell>
      <TableCell className={cell}>
        {call.arguments === "" ? (
          <AskedLink link={call.link} />
        ) : (
          // Long ones scroll in their box, so it can be reached with Tab.
          <div
            role="group"
            aria-label={`Arguments of ${call.source} · ${call.tool}`}
            tabIndex={0}
            className="focus-visible:ring-ring/50 max-h-40 overflow-auto rounded-sm font-mono text-xs whitespace-pre-wrap outline-none focus-visible:ring-[3px]"
          >
            {call.arguments}
          </div>
        )}
      </TableCell>
      <TableCell className={cell}>
        <ResultBadge result={call.result} />
        {call.name !== "" && <div className="mt-1">{call.name}</div>}
        {reason !== "" && <div className={`${muted} mt-1 text-xs`}>{reason}</div>}
      </TableCell>
      <TableCell className={`${cell} @max-xl:empty:hidden`}>
        {(call.result === "read" || call.chars > 0) && (
          <>
            {call.chars.toLocaleString("en-US")} <span className="@xl:hidden">characters</span>
          </>
        )}
      </TableCell>
    </TableRow>
  );
}

// AskedLink is the link that a run of v0.38.0 read. A long one is cut by the
// server and ends with "…": that is no address.
function AskedLink({ link }: { link: string }) {
  if (link.endsWith("…") || safeHref(link) === undefined) return <>{link}</>;
  return (
    <ExternalLink href={link} className="text-primary hover:underline">
      {link}
    </ExternalLink>
  );
}
