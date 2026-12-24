import { fireEvent, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { RepoKnowledgeView } from "./api";
import { RepoKnowledge } from "./RepoKnowledge";
import { fakeApi, type Reply } from "./test/fakeApi";
import { knowledgeRead, maintainer, repoKnowledge } from "./test/fixtures";
import { renderPart } from "./test/renderPart";

afterEach(() => vi.unstubAllGlobals());

const path = "/api/repositories/main/acme/payments/knowledge";
const line = "The review reads the docs linked in the MR description from these sources. Nothing is searched or stored.";
const render_ = () => renderPart(<RepoKnowledge instance="main" project="acme/payments" />, maintainer);
const toggle = (name: string) => screen.getByRole("switch", { name });
const find = (name: string) => screen.findByRole("switch", { name });
const testBox = () => screen.queryByLabelText("Test with a link");
const gone = "reload the page: this source or tool is gone";

// held is a route that answers when the test says so.
function held() {
  const answers: ((r: Reply) => void)[] = [];
  return {
    route: () => new Promise<Reply>((r) => answers.push(r)),
    answer: async (times: number, reply: Reply) => {
      await vi.waitFor(() => expect(answers).toHaveLength(times));
      answers[times - 1](reply);
    },
  };
}

// loseFocus puts the focus on the body, as a browser does when the focused
// control is disabled.
function loseFocus() {
  const other = document.body.appendChild(document.createElement("button"));
  other.focus();
  other.remove();
  expect(document.body).toHaveFocus();
}

// changed is the view with the switch of the tracker's tool off.
const changed = (): RepoKnowledgeView => {
  const view = structuredClone(repoKnowledge);
  view.sources[0].tools[0].on = false;
  return view;
};

describe("RepoKnowledge", () => {
  it("lists the sources of the owner team with a switch for each source and tool", async () => {
    fakeApi({ [`GET ${path}`]: { body: repoKnowledge } });
    const { container } = render_();
    await find("Issue tracker");
    expect(screen.getByText(line)).toBeInTheDocument();
    expect(screen.getByText("These sources come from the owner team, Payments.")).toBeInTheDocument();
    for (const [name, on, enabled] of [
      ["Issue tracker", true, true],
      ["get_issue of Issue tracker", true, true],
      ["Team wiki", false, true],
      // The tools of a source that is off keep their own switch.
      ["get_page of Team wiki", true, false],
      ["get_comment of Team wiki", false, false],
    ] as const) {
      expect(toggle(name)).toHaveProperty("checked", on);
      expect(toggle(name)).toHaveProperty("disabled", !enabled);
    }
    const wiki = screen.getByRole("group", { name: "Team wiki" });
    for (const text of [
      "Global",
      "Product docs of the platform team",
      "Get one page as markdown.",
      "https://docs.example.com/pages/{id}",
      "https://docs.example.com/p/{id}/**",
    ]) {
      expect(within(wiki).getByText(text)).toBeInTheDocument();
    }
    expect(screen.getByRole("group", { name: "Issue tracker" })).not.toHaveTextContent("Global");
    expect(testBox()).toBeInTheDocument();
    expect(screen.queryByText(/can change these switches/)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Save" })).not.toBeInTheDocument();
    expect(container.querySelector("[style]")).toBeNull();
  });

  it("saves a switch at once with all that is off, one at a time, and shows the answer", async () => {
    const put = held();
    const fake = fakeApi({ [`GET ${path}`]: { body: repoKnowledge }, [`PUT ${path}`]: put.route });
    render_();
    const pressed = await find("get_issue of Issue tracker");
    pressed.focus();
    fireEvent.click(pressed);
    expect(await screen.findByRole("status")).toHaveTextContent("Saving…");
    for (const s of screen.getAllByRole("switch")) expect(s).toBeDisabled();
    expect(pressed).not.toBeChecked();
    loseFocus();

    // The page takes the answer, also what was not pressed here.
    const answer = changed();
    answer.sources[1].on = true;
    await put.answer(1, { body: answer });
    await vi.waitFor(() => expect(pressed).toBeEnabled());
    expect(fake.find("PUT", path)[0].body).toEqual({
      off: [
        { source: "src-tracker", tool: "get_issue" },
        { source: "src-wiki", tool: "" },
        { source: "src-wiki", tool: "get_comment" },
      ],
    });
    expect(pressed).not.toBeChecked();
    expect(toggle("Team wiki")).toBeChecked();
    await vi.waitFor(() => expect(pressed).toHaveFocus());
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
    expect(fake.find("GET", path)).toHaveLength(1);

    // A source goes off: the list keeps what its tools have.
    fireEvent.click(toggle("Issue tracker"));
    await vi.waitFor(() => expect(fake.find("PUT", path)).toHaveLength(2));
    expect(fake.find("PUT", path)[1].body).toEqual({
      off: [
        { source: "src-tracker", tool: "" },
        { source: "src-tracker", tool: "get_issue" },
        { source: "src-wiki", tool: "get_comment" },
      ],
    });
  });

  it("leaves the focus where the person went while a save runs", async () => {
    const put = held();
    fakeApi({ [`GET ${path}`]: { body: repoKnowledge }, [`PUT ${path}`]: put.route });
    render_();
    const pressed = await find("get_issue of Issue tracker");
    pressed.focus();
    fireEvent.click(pressed);
    await screen.findByRole("status");
    screen.getByLabelText("Test with a link").focus();
    await put.answer(1, { body: changed() });
    await vi.waitFor(() => expect(pressed).toBeEnabled());
    expect(screen.getByLabelText("Test with a link")).toHaveFocus();
  });

  it("puts a refused switch back, shows why near it and reads the list again", async () => {
    let view = repoKnowledge;
    const put = held();
    const fake = fakeApi({ [`GET ${path}`]: () => ({ body: view }), [`PUT ${path}`]: put.route });
    render_();
    const pressed = await find("get_issue of Issue tracker");
    pressed.focus();
    fireEvent.click(pressed);
    await screen.findByRole("status");
    loseFocus();
    await put.answer(1, { status: 500, body: { error: "could not save" } });
    const row = () => toggle("get_issue of Issue tracker").closest("li") as HTMLElement;
    expect(await within(row()).findByRole("alert")).toHaveTextContent("could not save");
    expect(pressed).toBeChecked();
    expect(pressed).toBeEnabled();
    await vi.waitFor(() => expect(pressed).toHaveFocus());
    expect(fake.find("GET", path)).toHaveLength(2);

    // The pressed source is gone: the new list has no row for the error.
    view = { ...repoKnowledge, sources: [repoKnowledge.sources[0]] };
    fireEvent.click(toggle("Team wiki"));
    await put.answer(2, { status: 400, body: { error: gone } });
    await vi.waitFor(() => expect(screen.queryByRole("switch", { name: "Team wiki" })).not.toBeInTheDocument());
    expect(await screen.findByRole("alert")).toHaveTextContent(gone);
    expect(screen.getAllByRole("alert")).toHaveLength(1);
    expect(toggle("Issue tracker")).toBeEnabled();
  });

  it("shows who can't edit the switches as they are, with no Test box", async () => {
    fakeApi({ [`GET ${path}`]: { body: { ...repoKnowledge, canEdit: false, note: "Knowledge base is off for public repositories" } } });
    render_();
    await find("Issue tracker");
    for (const s of screen.getAllByRole("switch")) expect(s).toBeDisabled();
    expect(screen.getByText("Only admins and maintainers of team Payments can change these switches.")).toBeInTheDocument();
    expect(screen.getByText("Knowledge base is off for public repositories")).toBeInTheDocument();
    expect(testBox()).not.toBeInTheDocument();
  });

  it.each([
    [
      "no owner team",
      { team: null, note: "This repository has no owner team, so it uses no source.", sources: [] },
      ["This repository has no owner team, so it uses no source."],
      false,
    ],
    ["a team with no source", { sources: [] }, ["The owner team, Payments, has no source, so a review reads no linked doc."], false],
    ["a repository where nothing is read", { note: "could not check the repository's visibility" }, ["could not check the repository's visibility"], false],
    ["an old Job image", { imageNote: "Knowledge base needs pergent v0.17.0 or newer" }, ["Knowledge base needs pergent v0.17.0 or newer"], true],
    [
      "both notes",
      { imageNote: "Knowledge base needs pergent v0.17.0 or newer", note: "Knowledge base is off for public repositories" },
      ["Knowledge base needs pergent v0.17.0 or newer", "Knowledge base is off for public repositories"],
      false,
    ],
  ])("shows the text for %s", async (_, change, texts, box) => {
    fakeApi({ [`GET ${path}`]: { body: { ...repoKnowledge, ...change } } });
    render_();
    for (const text of texts) expect(await screen.findByText(text)).toBeInTheDocument();
    expect(testBox() !== null).toBe(box);
  });

  it("tests a link, and drops the result when a switch changes", async () => {
    const fake = fakeApi({
      [`GET ${path}`]: { body: repoKnowledge },
      [`PUT ${path}`]: { body: changed() },
      [`POST ${path}/test`]: { body: knowledgeRead },
    });
    render_();
    const link = "https://docs.example.com/pages/884";
    fireEvent.change(await screen.findByLabelText("Test with a link"), { target: { value: link } });
    fireEvent.click(screen.getByRole("button", { name: "Test" }));
    expect(await screen.findByText("Team wiki · get_page · 884 · 6,120 characters · 0.8 s")).toBeInTheDocument();
    expect(fake.find("POST", `${path}/test`)[0].body).toEqual({ link });
    fireEvent.click(toggle("get_issue of Issue tracker"));
    await vi.waitFor(() => expect(screen.queryByText(/6,120 characters/)).not.toBeInTheDocument());
    expect(screen.getByLabelText("Test with a link")).toHaveValue(link);
  });
});
