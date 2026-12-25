// What a review read of the docs that the change's description links, on the
// review's page. The links, the names of the docs and the reasons come from
// outside: they are shown as text only.
import { Card, CardHeader, CardTitle } from "@/components/ui/card";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";

import { safeHref, type RunKnowledgeCallView, type RunKnowledgeView } from "./api";
import { ResultBadge } from "./KnowledgeCalls";
import { ExternalLink } from "./ui";

// On a phone the table is a list: each cell is a line of its row.
const head = "h-auto py-2 whitespace-normal";
const cell = "align-top wrap-anywhere max-sm:block max-sm:px-4 max-sm:py-0.5";
const muted = "text-muted-foreground";

export function RunKnowledge({ knowledge }: { knowledge: RunKnowledgeView }) {
  return (
    <Card role="region" aria-label="Knowledge base" className="gap-0 overflow-hidden py-0">
      <CardHeader className="py-3">
        <CardTitle>Knowledge base</CardTitle>
      </CardHeader>
      {knowledge.note !== "" && <div className="border-t px-4 py-3 text-sm wrap-anywhere">{knowledge.note}</div>}
      {knowledge.calls.length > 0 && (
        <div className="border-t">
          <Table className="max-sm:block sm:table-fixed">
            <TableHeader className="max-sm:sr-only">
              <TableRow>
                <TableHead className={`${head} w-[38%] pl-4`}>Link in the description</TableHead>
                <TableHead className={`${head} w-[24%]`}>Source and tool</TableHead>
                <TableHead className={`${head} w-[23%]`}>Result</TableHead>
                <TableHead className={head}>Characters</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody className="max-sm:block">
              {knowledge.calls.map((r, i) => (
                <LinkRow key={i} row={r} />
              ))}
            </TableBody>
          </Table>
        </div>
      )}
    </Card>
  );
}

function LinkRow({ row }: { row: RunKnowledgeCallView }) {
  // A long link is cut by the server and ends with "…": that is no address.
  const isLink = !row.link.endsWith("…") && safeHref(row.link) !== undefined;
  return (
    <TableRow className="max-sm:block max-sm:py-2">
      <TableCell className={`${cell} pl-4`}>
        {isLink ? (
          <ExternalLink href={row.link} className="text-primary hover:underline">
            {row.link}
          </ExternalLink>
        ) : (
          row.link
        )}
        {row.name !== "" && <div className={`${muted} text-xs`}>{row.name}</div>}
      </TableCell>
      <TableCell className={cell}>
        {row.source === "" ? <span className={muted}>no source</span> : `${row.source} · ${row.tool}`}
      </TableCell>
      <TableCell className={cell}>
        <ResultBadge result={row.result} />
        {row.reason !== "" && <div className={`${muted} mt-1 text-xs`}>{row.reason}</div>}
      </TableCell>
      <TableCell className={`${cell} max-sm:empty:hidden`}>
        {(row.result === "read" || row.chars > 0) && (
          <>
            {row.chars.toLocaleString("en-US")} <span className="sm:hidden">characters</span>
          </>
        )}
      </TableCell>
    </TableRow>
  );
}
