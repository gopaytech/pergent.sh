import { Link } from "react-router";

import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";

import { paths, type SecurityCountsView, type SecurityScanListItem } from "../api";
import { categoriesText } from "../securityCategories";
import { Ago, Pill, count } from "../ui";
import { scanStateTone } from "./SecurityScans";

// openText is the open findings of a scan by severity: "C 0 · H 1 · M 2 · L 0".
const openText = (o: SecurityCountsView) => `C ${o.critical} · H ${o.high} · M ${o.medium} · L ${o.low}`;

// ScanRows lists security scans across repositories, as the Security scans
// page and the overview's "Recent security scans" show them. A row opens the
// scan on its repository's Security tab.
// The table sits under a card's header, so it draws its own top line.
export default function ScanRows({ items, empty }: { items: SecurityScanListItem[]; empty: string }) {
  if (items.length === 0) return <div className="text-muted-foreground border-t px-4 py-6 text-sm">{empty}</div>;
  return (
    <div className="border-t">
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead>Repository</TableHead>
            <TableHead>State</TableHead>
            <TableHead>Mode</TableHead>
            <TableHead>Categories</TableHead>
            <TableHead>Tokens</TableHead>
            <TableHead>Open findings</TableHead>
            <TableHead>Started by</TableHead>
            <TableHead>When</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {items.map(({ instance, project, scan, open }) => {
            const [tone, label] = scanStateTone[scan.state];
            return (
              <TableRow key={`${instance}/${project}/${scan.id}`}>
                <TableCell>
                  <Link className="text-foreground font-medium hover:underline" to={paths.repoSecurity(instance, project, { scan: scan.id })}>
                    {project} #{scan.number}
                  </Link>
                </TableCell>
                <TableCell>
                  <Pill tone={tone}>{label}</Pill>
                </TableCell>
                <TableCell>{scan.mode === "continue" ? "Continue" : "Fresh"}</TableCell>
                <TableCell className="whitespace-normal break-words">{categoriesText(scan.categories)}</TableCell>
                <TableCell>{scan.tokens ? count(scan.tokens.total) : ""}</TableCell>
                <TableCell className="whitespace-nowrap tabular-nums">{openText(open)}</TableCell>
                <TableCell>{scan.startedBy}</TableCell>
                <TableCell className="text-muted-foreground whitespace-nowrap">
                  <Ago t={scan.queuedAt} />
                </TableCell>
              </TableRow>
            );
          })}
        </TableBody>
      </Table>
    </div>
  );
}
