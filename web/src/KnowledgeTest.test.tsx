import { fireEvent, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { KnowledgeTestView } from "./api";
import { KnowledgeTest } from "./KnowledgeTest";
import { fakeApi, type Reply } from "./test/fakeApi";
import { knowledgeFound } from "./test/fixtures";
import { renderPart } from "./test/renderPart";

afterEach(() => vi.unstubAllGlobals());

const path = "/api/admin/knowledge/test";
const text = "Implements the checkout PRD.\nSee PROJ-9.";
const box = () => screen.getByLabelText("Type what an MR description would say");
const typeText = (value: string) => fireEvent.change(box(), { target: { value } });
const press = () => fireEvent.click(screen.getByRole("button", { name: "Test" }));
const changedText = "Something changed since this Test, so its answer is not shown.";
const changedErrorText = "Something changed since this Test, so its error is not shown.";

describe("KnowledgeTest", () => {
  it("has a text area in which Enter adds a line and sends nothing", async () => {
    const fake = fakeApi({});
    const submit = vi.fn((e: React.FormEvent) => e.preventDefault());
    renderPart(
      <form onSubmit={submit}>
        <KnowledgeTest path={path} />
      </form>,
    );
    expect(box().tagName).toBe("TEXTAREA");
    expect(box()).toHaveAccessibleDescription("Sends this text to the model and uses tokens. It can take 2 minutes.");
    await userEvent.type(box(), "a{Enter}b");
    expect(box()).toHaveValue("a\nb");
    expect(submit).not.toHaveBeenCalled();
    expect(fake.calls).toHaveLength(0);
  });

  it("posts the form's values with the text, waits, then shows the answer as plain text until something changes", async () => {
    let answer: (r: Reply) => void = () => undefined;
    const fake = fakeApi({ [`POST ${path}`]: () => new Promise<Reply>((r) => (answer = r)) });
    const form = (name: string) => <KnowledgeTest path={path} body={() => ({ name, headerValue: "Bearer secret-token" })} />;
    const { container, client, rerender } = renderPart(form("Team wiki"));
    typeText(text);
    press();
    expect(await screen.findByRole("button", { name: "Testing…" })).toBeDisabled();
    await vi.waitFor(() => expect(fake.find("POST", path)).toHaveLength(1));
    expect(fake.find("POST", path)[0].body).toEqual({ name: "Team wiki", headerValue: "Bearer secret-token", text });
    expect(client.getMutationCache().getAll()[0].options.gcTime).toBe(0);

    answer({ body: knowledgeFound });
    expect(await screen.findByRole("status")).toHaveTextContent(/^sonnet-main · 5\.1 s · 8,214 tokens$/);
    expect(within(screen.getByRole("table", { name: "Calls" })).getAllByRole("row")).toHaveLength(4);
    const docs = screen.getByRole("region", { name: "What a review would get" });
    expect(docs).toHaveTextContent("<b>Checkout</b> PRD · Team wiki · get_page");
    // The text scrolls in its box, so the keyboard must reach it.
    const doc = within(docs).getByRole("group", { name: "Text of <b>Checkout</b> PRD" });
    expect(doc.textContent).toBe(knowledgeFound.docs[0].text);
    expect(doc).toHaveAttribute("tabindex", "0");
    expect(container.querySelector("pre b, i, [style]")).toBeNull();

    // The answer was for that text and that form.
    const gone = () => {
      expect(screen.queryByRole("table")).not.toBeInTheDocument();
      expect(container.querySelector("pre")).toBeNull();
      expect(screen.getByRole("status")).toHaveTextContent(changedText);
    };
    typeText("Another text");
    gone();
    typeText(text);
    expect(screen.getByRole("table")).toBeInTheDocument();
    rerender(form("Another name"));
    gone();
  });

  it.each<[string, Partial<KnowledgeTestView>, RegExp]>([
    ["no token text when no model was asked", { entry: "", ms: 40, tokens: null }, /^0\.0 s/],
    [
      "that the provider reported no usage",
      { tokens: { ...knowledgeFound.tokens!, total: 0 }, tokensMissing: true },
      /^sonnet-main · 5\.1 s · The provider reported no usage/,
    ],
  ])("shows a note without calls and docs, and %s", async (_, change, facts) => {
    const note = "No doc was read: the model did not answer";
    fakeApi({ [`POST ${path}`]: { body: { ...knowledgeFound, calls: [], docs: [], note, ...change } } });
    const { container } = renderPart(<KnowledgeTest path={path} />);
    typeText(text);
    press();
    const status = await screen.findByRole("status");
    expect(status).toHaveTextContent(facts);
    expect(status).toHaveTextContent(note);
    if (change.tokens === null) expect(status).not.toHaveTextContent(/token|usage/);
    expect(screen.queryByRole("table")).not.toBeInTheDocument();
    expect(screen.queryByRole("region")).not.toBeInTheDocument();
    expect(container.querySelector("pre")).toBeNull();
  });

  it("shows the text in place of a body and sends nothing, and shows a refusal of the server as it is", async () => {
    let reply: Reply = {};
    const fake = fakeApi({ [`POST ${path}`]: () => reply });
    let refuse = true;
    renderPart(<KnowledgeTest path={path} body={() => (refuse ? "Type the header value again to use a new URL." : {})} />);
    press();
    expect(screen.getByRole("alert")).toHaveTextContent("Type the header value again to use a new URL.");
    expect(fake.calls).toHaveLength(0);
    refuse = false;
    for (const [status, error] of [
      [400, "type what an MR description would say, at most 16 KiB"],
      [409, "the test needs the model, and a limit is reached: team limit used up"],
      [503, "pergent.sh is restarting: run the test again in a minute"],
    ] as const) {
      reply = { status, body: { error } };
      press();
      expect(await screen.findByText(error)).toBeInTheDocument();
      expect(screen.getAllByRole("alert")).toHaveLength(1);
    }
  });

  it("says so when a Test fails after something changed, and shows no error then", async () => {
    const error = "the test needs the model, and a limit is reached: team limit used up";
    let answer: (r: Reply) => void = () => undefined;
    const fake = fakeApi({ [`POST ${path}`]: () => new Promise<Reply>((r) => (answer = r)) });
    renderPart(<KnowledgeTest path={path} />);
    typeText(text);
    press();
    await vi.waitFor(() => expect(fake.calls).toHaveLength(1));
    typeText("Another text");
    expect(screen.queryByText(changedErrorText)).not.toBeInTheDocument();
    answer({ status: 409, body: { error } });
    expect(await screen.findByText(changedErrorText)).toHaveAttribute("role", "status");
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(screen.queryByText(changedText)).not.toBeInTheDocument();

    // It is about that text, so with the text it is back.
    typeText(text);
    expect(screen.getByRole("alert")).toHaveTextContent(error);
    expect(screen.queryByText(changedErrorText)).not.toBeInTheDocument();
  });

  it("stops the request when the page is left, and not before", async () => {
    const fake = fakeApi({ [`POST ${path}`]: () => new Promise<Reply>(() => undefined) });
    const { unmount } = renderPart(<KnowledgeTest path={path} />);
    typeText(text);
    press();
    await vi.waitFor(() => expect(fake.calls).toHaveLength(1));
    const signal = vi.mocked(fetch).mock.calls[0][1]?.signal;
    expect(signal?.aborted).toBe(false);
    unmount();
    expect(signal?.aborted).toBe(true);
  });
});
