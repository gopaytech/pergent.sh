import { fireEvent, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { RepoKnowledgeView } from "./api";
import { RepoKnowledge } from "./RepoKnowledge";
import { fakeApi, type Reply } from "./test/fakeApi";
import { knowledgeFound, maintainer, repoKnowledge } from "./test/fixtures";
import { renderPart } from "./test/renderPart";

afterEach(() => vi.unstubAllGlobals());

const path = "/api/repositories/main/acme/payments/knowledge";
const line =
  "Before a review, a model reads the MR description and finds the docs it refers to in these sources. Doc text is not stored.";
const reconnect = "Connect and save again to use this source";
const render_ = () => renderPart(<RepoKnowledge instance="main" project="acme/payments" />, maintainer);
const toggle = (name: string) => screen.getByRole("switch", { name });
const find = (name: string) => screen.findByRole("switch", { name });
const testLabel = "Type what an MR description would say";
const testBox = () => screen.queryByLabelText(testLabel);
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
      ["Team wiki (global)", false, true],
      // The tools of a source that is off keep their own switch.
      ["get_page of Team wiki (global)", true, false],
      ["get_comment of Team wiki (global)", false, false],
    ] as const) {
      expect(toggle(name)).toHaveProperty("checked", on);
      expect(toggle(name)).toHaveProperty("disabled", !enabled);
    }
    const wiki = screen.getByRole("group", { name: "Team wiki (global)" });
    for (const text of [
      "Global",
      "Product docs of the platform team",
      "Get one page as markdown.",
    ]) {
      expect(within(wiki).getByText(text)).toBeInTheDocument();
    }
    expect(screen.getByRole("group", { name: "Issue tracker" })).not.toHaveTextContent("Global");
    expect(testBox()).toBeInTheDocument();
    expect(screen.queryByText(/can change these switches/)).not.toBeInTheDocument();
    expect(screen.queryByText(reconnect)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Save" })).not.toBeInTheDocument();
    expect(container.querySelector("[style]")).toBeNull();
  });

  it("saves a switch at once, names only that one, and shows the answer", async () => {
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
    expect(fake.find("PUT", path)[0].body).toEqual({ source: "src-tracker", tool: "get_issue", on: false });
    expect(pressed).not.toBeChecked();
    expect(toggle("Team wiki (global)")).toBeChecked();
    await vi.waitFor(() => expect(pressed).toHaveFocus());
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
    expect(fake.find("GET", path)).toHaveLength(1);

    // A whole source has the tool "". Off, then on again.
    fireEvent.click(toggle("Team wiki (global)"));
    await put.answer(2, { body: repoKnowledge });
    await vi.waitFor(() => expect(toggle("Team wiki (global)")).toBeEnabled());
    fireEvent.click(toggle("Team wiki (global)"));
    await vi.waitFor(() => expect(fake.find("PUT", path)).toHaveLength(3));
    expect(fake.find("PUT", path).slice(1).map((c) => c.body)).toEqual([
      { source: "src-wiki", tool: "", on: false },
      { source: "src-wiki", tool: "", on: true },
    ]);
  });

  it("sends one save for two clicks in a row", async () => {
    const put = held();
    const fake = fakeApi({ [`GET ${path}`]: { body: repoKnowledge }, [`PUT ${path}`]: put.route });
    render_();
    const first = await find("get_issue of Issue tracker");
    // No render comes between the two, so the second switch is not disabled yet.
    fireEvent.click(first);
    fireEvent.click(toggle("Team wiki (global)"));
    await put.answer(1, { body: changed() });
    await vi.waitFor(() => expect(first).toBeEnabled());
    expect(fake.find("PUT", path)).toHaveLength(1);
    expect(toggle("Team wiki (global)")).not.toBeChecked();
  });

  it.each([
    ["saved", { body: changed() }, false],
    ["refused", { status: 500, body: { error: "could not save" } }, true],
  ])("stays locked when it comes back during a save, and shows what the server has once it is %s", async (_, reply, checked) => {
    const put = held();
    const fake = fakeApi({ [`GET ${path}`]: { body: repoKnowledge }, [`PUT ${path}`]: put.route });
    const { client, rerender } = render_();
    const section = <RepoKnowledge instance="main" project="acme/payments" />;
    fireEvent.click(await find("get_issue of Issue tracker"));
    await screen.findByRole("status");

    // Another tab, and back.
    rerender(<></>);
    rerender(section);
    for (const s of screen.getAllByRole("switch")) expect(s).toBeDisabled();
    fireEvent.click(toggle("Team wiki (global)"));
    expect(fake.find("PUT", path)).toHaveLength(1);

    // The save ends while the section is away.
    rerender(<></>);
    await put.answer(1, reply);
    await vi.waitFor(() => expect(client.isMutating()).toBe(0));
    rerender(section);
    const pressed = await find("get_issue of Issue tracker");
    await vi.waitFor(() => expect(pressed).toBeEnabled());
    expect(pressed).toHaveProperty("checked", checked);
    // A refused save reads the list again.
    await vi.waitFor(() => expect(fake.find("GET", path)).toHaveLength(checked ? 2 : 1));
  });

  it("keeps the answer of a save over a read that is answered after it", async () => {
    const put = held();
    const get = held();
    let reads = 0;
    fakeApi({ [`GET ${path}`]: () => (reads++ === 0 ? { body: repoKnowledge } : get.route()), [`PUT ${path}`]: put.route });
    const { client } = render_();
    const pressed = await find("get_issue of Issue tracker");
    fireEvent.click(pressed);
    await screen.findByRole("status");
    // A read starts while the save runs, and still has the old state.
    void client.invalidateQueries({ queryKey: ["repo-knowledge"] });
    await vi.waitFor(() => expect(reads).toBe(2));
    await put.answer(1, { body: changed() });
    await vi.waitFor(() => expect(pressed).toBeEnabled());
    await get.answer(1, { body: repoKnowledge });
    await vi.waitFor(() => expect(client.isFetching()).toBe(0));
    expect(client.getQueryData(["repo-knowledge", "main", "acme/payments"])).toEqual(changed());
    expect(pressed).not.toBeChecked();
  });

  it("gives the focus to the section when the pressed switch comes back disabled", async () => {
    const put = held();
    fakeApi({ [`GET ${path}`]: { body: repoKnowledge }, [`PUT ${path}`]: put.route });
    render_();
    const pressed = await find("get_issue of Issue tracker");
    pressed.focus();
    fireEvent.click(pressed);
    await screen.findByRole("status");
    loseFocus();
    // Another person switched the whole source off.
    const answer = changed();
    answer.sources[0].on = false;
    await put.answer(1, { body: answer });
    await vi.waitFor(() => expect(pressed.closest('[tabindex="-1"]')).toHaveFocus());
    expect(pressed).toBeDisabled();
  });

  it("tells a global source from a team source of the same name", async () => {
    const view = structuredClone(repoKnowledge);
    view.sources[0].name = view.sources[1].name = "Wiki";
    view.sources[1].tools[0].name = view.sources[0].tools[0].name;
    fakeApi({ [`GET ${path}`]: { body: view } });
    render_();
    for (const name of ["Wiki", "get_issue of Wiki", "Wiki (global)", "get_issue of Wiki (global)"]) {
      expect(await find(name)).toBeInTheDocument();
    }
    for (const name of ["Wiki", "Wiki (global)"]) {
      expect(screen.getByRole("group", { name })).toBeInTheDocument();
      expect(screen.getByRole("list", { name: `Tools of ${name}` })).toBeInTheDocument();
    }
  });

  it("leaves the focus where the person went while a save runs", async () => {
    const put = held();
    fakeApi({ [`GET ${path}`]: { body: repoKnowledge }, [`PUT ${path}`]: put.route });
    render_();
    const pressed = await find("get_issue of Issue tracker");
    pressed.focus();
    fireEvent.click(pressed);
    await screen.findByRole("status");
    screen.getByLabelText(testLabel).focus();
    await put.answer(1, { body: changed() });
    await vi.waitFor(() => expect(pressed).toBeEnabled());
    expect(screen.getByLabelText(testLabel)).toHaveFocus();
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
    fireEvent.click(toggle("Team wiki (global)"));
    await put.answer(2, { status: 400, body: { error: gone } });
    await vi.waitFor(() => expect(screen.queryByRole("switch", { name: "Team wiki (global)" })).not.toBeInTheDocument());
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
    ["a team with no source", { sources: [] }, ["The owner team, Payments, has no source, so a review reads no doc."], false],
    ["a repository where nothing is read", { note: "could not check the repository's visibility" }, ["could not check the repository's visibility"], false],
    ["too many tools", { note: "Too many tools are on: switch some off" }, ["Too many tools are on: switch some off"], false],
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

  it.each([true, false])("says which source must be connected again, also when canEdit is %s", async (canEdit) => {
    const view = { ...structuredClone(repoKnowledge), canEdit };
    view.sources[0].reconnect = true;
    fakeApi({ [`GET ${path}`]: { body: view } });
    render_();
    await find("Issue tracker");
    expect(within(screen.getByRole("group", { name: "Issue tracker" })).getByText(reconnect)).toBeInTheDocument();
    expect(screen.getAllByText(reconnect)).toHaveLength(1);
    expect(toggle("Issue tracker")).toHaveProperty("disabled", !canEdit);
  });

  it("says why nothing is read above the switches, which stay usable", async () => {
    const notes = { imageNote: "Knowledge base needs pergent v0.17.0 or newer", note: "Knowledge base is off for public repositories" };
    fakeApi({ [`GET ${path}`]: { body: { ...repoKnowledge, ...notes } } });
    render_();
    const first = await find("Issue tracker");
    for (const text of Object.values(notes)) {
      expect(screen.getByText(text).compareDocumentPosition(first) & Node.DOCUMENT_POSITION_FOLLOWING, text).toBeTruthy();
    }
    expect(first).toBeEnabled();
  });

  it("tests a text, and drops the answer when a switch changes", async () => {
    const fake = fakeApi({
      [`GET ${path}`]: { body: repoKnowledge },
      [`PUT ${path}`]: { body: changed() },
      [`POST ${path}/test`]: { body: knowledgeFound },
    });
    render_();
    const text = "Implements the checkout PRD";
    fireEvent.change(await screen.findByLabelText(testLabel), { target: { value: text } });
    fireEvent.click(screen.getByRole("button", { name: "Test" }));
    expect(await screen.findByRole("table", { name: "Calls" })).toBeInTheDocument();
    expect(fake.find("POST", `${path}/test`)[0].body).toEqual({ text });
    fireEvent.click(toggle("get_issue of Issue tracker"));
    await vi.waitFor(() => expect(screen.queryByRole("table", { name: "Calls" })).not.toBeInTheDocument());
    expect(screen.getByLabelText(testLabel)).toHaveValue(text);
  });
});
