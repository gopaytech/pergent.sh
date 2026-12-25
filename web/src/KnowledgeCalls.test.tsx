import { render, screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";

import type { RunKnowledgeCallView } from "./api";
import { KnowledgeCalls, lookupTokens, resultText } from "./KnowledgeCalls";
import { knowledgeFound, runKnowledge, tok } from "./test/fixtures";

const rows = () => within(screen.getByRole("table", { name: "Calls" })).getAllByRole("row");
const cells = (row: HTMLElement) => within(row).getAllByRole("cell");

describe("resultText", () => {
  it.each([
    ["read", "Read"],
    ["searched", "Used to search"],
    ["failed", "Failed"],
    ["dropped", "Dropped: the review inputs are too large"],
    ["off", "off for this repository"],
    ["over_limit", "over the limit"],
    ["ignored", "ignored"],
    ["something_new", "something_new"],
    ["constructor", "constructor"],
  ])("shows %s as %s", (stored, shown) => {
    expect(resultText(stored)).toBe(shown);
  });
});

describe("lookupTokens", () => {
  it.each([
    ["nothing without a number", null, false, ""],
    ["the number", tok(8_000, 214), false, "8,214 tokens"],
    // unknown is about the parts of the number, not about a missing report.
    ["the number when only a part of it is unknown", tok(8_000, 214, { cacheRead: 0, cacheWrite: 0, reasoning: 0, unknown: 1 }), false, "8,214 tokens"],
    ["that there is no report", tok(0, 0), true, "The provider reported no usage"],
    [
      "that the number is too low",
      tok(8_000, 214),
      true,
      "at least 8,214 tokens · The provider reported no usage for some requests",
    ],
  ])("says %s", (_, tokens, missing, shown) => {
    expect(lookupTokens(tokens, missing)).toBe(shown);
  });
});

describe("KnowledgeCalls", () => {
  it("has a row for each call with what was asked, its result and why, all as text", () => {
    const dropped: RunKnowledgeCallView = { ...knowledgeFound.calls[1], result: "dropped", reason: "It is the ticket." };
    const { container } = render(<KnowledgeCalls calls={[...knowledgeFound.calls, dropped]} />);
    expect(within(rows()[0]).getAllByRole("columnheader").map((h) => h.textContent)).toEqual([
      "Source and tool",
      "Asked for",
      "Result",
      "Characters",
    ]);
    const text = rows()
      .slice(1)
      .map((r) => cells(r).map((c) => c.textContent));
    expect(text).toEqual([
      ["Team wiki · search", '{"query":"<b>checkout</b> refunds"}', "Used to search", "912 characters"],
      ["Team wiki · get_page", '{"pageId":"884"}', "Read<b>Checkout</b> PRDWhy: The text names <i>this</i> PRD.", "6,120 characters"],
      ["Issue tracker · get_issue", '{"key":"PROJ-9"}', "Failed<i>403</i>: the bot account cannot read it", ""],
      [
        "Team wiki · get_page",
        '{"pageId":"884"}',
        "Dropped: the review inputs are too large<b>Checkout</b> PRDWhy: It is the ticket.",
        "6,120 characters",
      ],
    ]);
    // Long arguments scroll in their box, so the keyboard must reach it.
    const asked = within(rows()[1]).getByRole("group", { name: "Arguments of Team wiki · search" });
    expect(asked).toHaveTextContent('{"query":"<b>checkout</b> refunds"}');
    expect(asked).toHaveAttribute("tabindex", "0");
    expect(container.querySelector("b, i, a")).toBeNull();
    expect(container.querySelector("[style]")).toBeNull();
  });

  it("shows the link of a run of v0.38.0 in place of the arguments, and links only a whole http address", () => {
    const [read, , ignored] = runKnowledge.calls;
    const reason = "the link is longer than 2,000 characters";
    const texts = [
      "javascript:alert(1)",
      "data:text/html,x",
      "//docs.example.com/pages/1",
      "PROJ-123",
      `https://docs.example.com/${"a".repeat(40)}…`,
    ];
    render(<KnowledgeCalls calls={[read, { ...ignored, reason }, ...texts.map((link) => ({ ...ignored, link }))]} />);
    const link = within(rows()[1]).getByRole("link", { name: read.link });
    expect(link).toHaveAttribute("href", read.link);
    expect(link).toHaveAttribute("rel", "noopener noreferrer");
    expect(cells(rows()[1])[2]).toHaveTextContent(/^Read<b>Checkout<\/b> PRD$/);
    expect(cells(rows()[2])[0]).toHaveTextContent("no source");
    // No model gave this reason: it is not why a doc was chosen.
    expect(cells(rows()[2])[2].textContent).toBe(`ignored${reason}`);
    texts.forEach((text, i) => {
      expect(cells(rows()[i + 3])[1]).toHaveTextContent(text);
      expect(within(rows()[i + 3]).queryByRole("link")).not.toBeInTheDocument();
    });
  });
});
