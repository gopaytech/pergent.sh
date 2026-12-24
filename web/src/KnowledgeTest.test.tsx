import { fireEvent, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { KnowledgeTestView } from "./api";
import { KnowledgeTest, resultText } from "./KnowledgeTest";
import { fakeApi, type Reply } from "./test/fakeApi";
import { knowledgeRead } from "./test/fixtures";
import { renderPart } from "./test/renderPart";

afterEach(() => vi.unstubAllGlobals());

const path = "/api/admin/knowledge/test";
const link = "https://docs.example.com/pages/884";
const typeLink = (text: string) => fireEvent.change(screen.getByLabelText("Test with a link"), { target: { value: text } });
const press = () => fireEvent.click(screen.getByRole("button", { name: "Test" }));

describe("resultText", () => {
  it.each([
    ["read", "read"],
    ["failed", "failed"],
    ["off", "off for this repository"],
    ["over_limit", "over the limit"],
    ["ignored", "ignored"],
    ["dropped", "dropped: the review inputs are too large"],
    ["something_new", "something_new"],
    ["constructor", "constructor"],
  ])("shows %s as %s", (stored, shown) => {
    expect(resultText(stored)).toBe(shown);
  });
});

describe("KnowledgeTest", () => {
  it("posts the form's values with the link, says Testing…, then shows the doc as plain text", async () => {
    let answer: (r: Reply) => void = () => undefined;
    const fake = fakeApi({ [`POST ${path}`]: () => new Promise<Reply>((r) => (answer = r)) });
    const { container, client } = renderPart(<KnowledgeTest path={path} body={() => ({ name: "Team wiki", headerValue: "Bearer secret-token" })} />);
    typeLink(`  ${link} `);
    press();
    expect(await screen.findByRole("button", { name: "Testing…" })).toBeDisabled();
    await vi.waitFor(() => expect(fake.find("POST", path)).toHaveLength(1));
    expect(fake.find("POST", path)[0].body).toEqual({ name: "Team wiki", headerValue: "Bearer secret-token", link });
    expect(client.getMutationCache().getAll()[0].options.gcTime).toBe(0);

    answer({ body: knowledgeRead });
    const status = await screen.findByRole("status");
    expect(status).toHaveTextContent("read");
    expect(status).toHaveTextContent("Team wiki · get_page · 884 · 6,120 characters · 0.8 s");
    const pre = container.querySelector("pre")!;
    expect(pre.textContent).toBe(knowledgeRead.text);
    expect(pre.querySelector("b")).toBeNull();
    expect(container.querySelector("[style]")).toBeNull();

    // The result was for that link: another one has none yet.
    typeLink("https://docs.example.com/pages/9");
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
    expect(container.querySelector("pre")).toBeNull();
  });

  it("posts only the link with no body, and shows why a read failed", async () => {
    const failed: KnowledgeTestView = { ...knowledgeRead, result: "failed", reason: "the server refused the header value (HTTP 401)", text: "", chars: 0 };
    const fake = fakeApi({ [`POST ${path}`]: { body: failed } });
    const { container } = renderPart(<KnowledgeTest path={path} />);
    typeLink(link);
    // Enter tests, and is stopped so that it does not submit a form around it.
    expect(fireEvent.keyDown(screen.getByLabelText("Test with a link"), { key: "Enter" })).toBe(false);
    const status = await screen.findByRole("status");
    expect(status).toHaveTextContent("failed");
    expect(status).toHaveTextContent("the server refused the header value (HTTP 401)");
    expect(status).not.toHaveTextContent("characters");
    expect(container.querySelector("pre")).toBeNull();
    expect(fake.find("POST", path)[0].body).toEqual({ link });
  });

  it("shows the text in place of a body and sends nothing, and shows a refusal of the server", async () => {
    const fake = fakeApi({ [`POST ${path}`]: { status: 429, body: { error: "a test is already running" } } });
    let refuse = true;
    renderPart(<KnowledgeTest path={path} body={() => (refuse ? "Type the header value again to use a new URL." : {})} />);
    typeLink(link);
    press();
    expect(screen.getByRole("alert")).toHaveTextContent("Type the header value again to use a new URL.");
    expect(fake.calls).toHaveLength(0);
    refuse = false;
    press();
    expect(await screen.findByText("a test is already running")).toBeInTheDocument();
    expect(screen.queryByText("Type the header value again to use a new URL.")).not.toBeInTheDocument();
  });
});
