import { render, screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";

import type { RunKnowledgeView } from "./api";
import { RunKnowledge } from "./RunKnowledge";
import { runKnowledge, runLookup, tok } from "./test/fixtures";

const card = () => screen.getByRole("region", { name: "Knowledge base" });
const table = () => within(card()).queryByRole("table", { name: "Calls" });
const follows = (a: HTMLElement, b: HTMLElement) => a.compareDocumentPosition(b) === Node.DOCUMENT_POSITION_FOLLOWING;

describe("RunKnowledge", () => {
  it("lists what the lookup asked, why it chose a doc, and its tokens under the table, all as text", () => {
    const { container } = render(<RunKnowledge knowledge={runLookup} />);
    const rows = within(table()!).getAllByRole("row");
    expect(within(rows[0]).getAllByRole("columnheader").map((h) => h.textContent)).toEqual([
      "Source and tool",
      "Asked for",
      "Result",
      "Characters",
    ]);
    expect(rows).toHaveLength(4);
    expect(rows[1]).toHaveTextContent('Team wiki · search{"query":"<b>checkout</b> refunds"}Used to search912 characters');
    expect(rows[2]).toHaveTextContent("Read<b>Checkout</b> PRDWhy: The text names <i>this</i> PRD.");
    expect(follows(table()!, screen.getByText("knowledge-lookup: 8,214 tokens"))).toBe(true);
    expect(container.querySelector("b, i, [style]")).toBeNull();
  });

  it("still lists the links of a run of v0.38.0, with no word about tokens", () => {
    render(<RunKnowledge knowledge={runKnowledge} />);
    expect(within(table()!).getByRole("link", { name: "https://docs.example.com/pages/884" })).toBeInTheDocument();
    expect(card()).not.toHaveTextContent(/knowledge-lookup|token|usage/);
  });

  it("shows the note above the table", () => {
    const note = "Same docs as the review before, read again";
    render(<RunKnowledge knowledge={{ ...runLookup, note, tokens: null }} />);
    expect(follows(screen.getByText(note), table()!)).toBe(true);
  });

  const nothing: RunKnowledgeView = { note: "", calls: [], tokens: null, tokensMissing: false };
  const note = "The lookup found nothing to read in the description";
  it.each<[string, Partial<RunKnowledgeView>, string]>([
    ["only a note", { note }, note],
    ["only tokens", { tokens: tok(8_000, 214) }, "knowledge-lookup: 8,214 tokens"],
    ["a note and tokens", { note, tokens: tok(8_000, 214) }, `${note}knowledge-lookup: 8,214 tokens`],
    ["tokens that the provider did not report", { note, tokens: tok(0, 0), tokensMissing: true }, `${note}knowledge-lookup: The provider reported no usage`],
  ])("shows %s, and no table", (_, change, text) => {
    render(<RunKnowledge knowledge={{ ...nothing, ...change }} />);
    expect(card().textContent).toBe(`Knowledge base${text}`);
    expect(table()).toBeNull();
  });

  it("is no card when there is nothing to say", () => {
    const { container } = render(<RunKnowledge knowledge={nothing} />);
    expect(container).toBeEmptyDOMElement();
  });
});
