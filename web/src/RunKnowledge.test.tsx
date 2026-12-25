import { render, screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";

import type { RunKnowledgeCallView } from "./api";
import { RunKnowledge } from "./RunKnowledge";
import { runKnowledge } from "./test/fixtures";

const rows = () => within(screen.getByRole("table")).getAllByRole("row");
const cells = (row: HTMLElement) => within(row).getAllByRole("cell");

describe("RunKnowledge", () => {
  it("lists each link with its source, tool, result and characters, all as text", () => {
    const { container } = render(<RunKnowledge knowledge={runKnowledge} />);
    expect(screen.getByRole("region", { name: "Knowledge base" })).toBeInTheDocument();
    expect(within(rows()[0]).getAllByRole("columnheader").map((h) => h.textContent)).toEqual([
      "Link in the description",
      "Source and tool",
      "Result",
      "Characters",
    ]);
    const [, read, failed, ignored] = rows();
    expect(cells(read)[0]).toHaveTextContent("https://docs.example.com/pages/884");
    expect(cells(read)[0]).toHaveTextContent("<b>Checkout</b> PRD");
    expect(cells(read)[1]).toHaveTextContent("Team wiki · get_page");
    expect(cells(read)[2]).toHaveTextContent(/^Read$/);
    expect(cells(read)[3]).toHaveTextContent(/^6,120 characters$/);
    expect(cells(failed)[2]).toHaveTextContent("Failed<i>403</i>: the bot account cannot read it");
    expect(cells(failed)[3]).toBeEmptyDOMElement();
    expect(cells(ignored)[1]).toHaveTextContent("no source");
    expect(cells(ignored)[2]).toHaveTextContent(/^ignored$/);
    expect(container.querySelector("b b, i")).toBeNull();
    expect(container.querySelector("[style]")).toBeNull();

    const link = within(read).getByRole("link", { name: "https://docs.example.com/pages/884" });
    expect(link).toHaveAttribute("href", "https://docs.example.com/pages/884");
    expect(link).toHaveAttribute("target", "_blank");
    expect(link.getAttribute("rel")?.split(" ").sort()).toEqual(["noopener", "noreferrer"]);
  });

  it("makes no link of an address that is not http or https, or that was cut", () => {
    const texts = [
      "javascript:alert(1)",
      "data:text/html,x",
      "//docs.example.com/pages/1",
      "PROJ-123",
      `https://docs.example.com/pages/${"a".repeat(40)}…`,
    ];
    const link = (text: string): RunKnowledgeCallView => ({ ...runKnowledge.calls[2], link: text });
    render(<RunKnowledge knowledge={{ ...runKnowledge, calls: texts.map(link) }} />);
    for (const text of texts) expect(screen.getByText(text)).toBeInTheDocument();
    expect(screen.queryByRole("link")).not.toBeInTheDocument();
  });

  it("shows the note above the table, or alone", () => {
    const note = "No doc was read: the author has no write access";
    const { rerender } = render(<RunKnowledge knowledge={{ ...runKnowledge, note }} />);
    expect(screen.getByText(note).compareDocumentPosition(screen.getByRole("table"))).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
    rerender(<RunKnowledge knowledge={{ ...runKnowledge, note, calls: [] }} />);
    expect(screen.getByText(note)).toBeInTheDocument();
    expect(screen.queryByRole("table")).not.toBeInTheDocument();
  });
});
