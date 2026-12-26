import { fireEvent, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import { KnowledgeSources } from "./KnowledgeSources";
import { fakeApi, type Reply } from "./test/fakeApi";
import { knowledgeGlobal, knowledgeTeam, knowledgeTeamViewer, maintainer, sourceTracker, viewer } from "./test/fixtures";
import { renderPart } from "./test/renderPart";

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

const line = "Before a review, a model reads the MR description and finds the docs it refers to in these sources. Doc text is not stored.";
const reconnectText = "Connect and save again to use this source";
const source = (name: string) => screen.findByRole("group", { name });

describe("KnowledgeSources", () => {
  it("lists the global sources with their tools and health", async () => {
    const broken = { ...sourceTracker, headerBroken: true };
    fakeApi({ "GET /api/admin/knowledge": { body: { ...knowledgeGlobal, sources: [knowledgeGlobal.sources[0], broken] } } });
    const { container } = renderPart(<KnowledgeSources scope="global" />);
    const wiki = await source("Team wiki");
    expect(screen.getByText(line)).toBeInTheDocument();
    for (const text of [
      "Product docs of the platform team",
      "https://mcp.example.com/mcp",
      "Server: Wiki MCP Server · version 1.4.0",
      "Teams: Payments",
      "get_page",
      "Last 7 days: 120 calls worked, 30 failed · last error: no answer in 30 seconds",
    ]) {
      expect(within(wiki).getByText(text)).toBeInTheDocument();
    }
    const tracker = await source("Issue tracker");
    expect(within(tracker).getByText("Last 7 days: no calls")).toBeInTheDocument();
    expect(tracker).not.toHaveTextContent("last error");
    expect(tracker).not.toHaveTextContent("Server:");
    expect(screen.queryByText(reconnectText)).not.toBeInTheDocument();
    expect(within(tracker).getByText("No team uses it yet.")).toBeInTheDocument();
    expect(tracker).toHaveTextContent("Nothing is read until it is typed again.");
    expect(wiki).not.toHaveTextContent("Nothing is read until it is typed again.");
    for (const name of ["Edit Team wiki", "Remove Team wiki", "Add source"]) {
      expect(screen.getByRole("button", { name })).toBeInTheDocument();
    }
    expect(screen.queryByRole("heading", { name: "From global settings" })).not.toBeInTheDocument();
    expect(container.querySelector("[style]")).toBeNull();
  });

  it("says at a source of v0.38.0 to connect and save again, to who can and who can't edit it", async () => {
    const [own, shared] = [knowledgeTeamViewer.sources[0], knowledgeTeamViewer.global[0]];
    fakeApi({ "GET /api/teams/2/knowledge": { body: { ...knowledgeTeamViewer, sources: [{ ...own, reconnect: true }], global: [{ ...shared, reconnect: true }] } } });
    renderPart(<KnowledgeSources scope={{ team: 2 }} />, viewer);
    for (const name of ["Issue tracker", "Team wiki"]) expect(within(await source(name)).getByText(reconnectText)).toBeInTheDocument();
  });

  it("shows a viewer of a team both lists, with no address and no buttons", async () => {
    fakeApi({ "GET /api/teams/2/knowledge": { body: knowledgeTeamViewer } });
    const { container } = renderPart(<KnowledgeSources scope={{ team: 2 }} />, viewer);
    await source("Team wiki");
    expect(screen.getByText(line)).toBeInTheDocument();
    expect(within(screen.getByRole("region", { name: "Team sources" })).getByRole("group", { name: "Issue tracker" })).toBeInTheDocument();
    expect(within(screen.getByRole("region", { name: "From global settings" })).getByRole("group", { name: "Team wiki" })).toBeInTheDocument();
    expect(container).not.toHaveTextContent("mcp.example.com");
    expect(container).not.toHaveTextContent("tracker.example.com/mcp");
    expect(container).not.toHaveTextContent("Teams:");
    expect(container).not.toHaveTextContent("No team uses it yet.");
    expect(screen.queryByRole("button")).not.toBeInTheDocument();
  });

  it("gives a maintainer buttons for the team's own sources only, and Remove asks first", async () => {
    let removed = false;
    const fake = fakeApi({
      "GET /api/teams/2/knowledge": () => ({ body: removed ? { ...knowledgeTeam, sources: [] } : knowledgeTeam }),
      "DELETE /api/teams/2/knowledge/src-tracker": () => {
        removed = true;
        return { status: 204 };
      },
    });
    renderPart(<KnowledgeSources scope={{ team: 2 }} />, maintainer);
    const own = await source("Issue tracker");
    expect(within(await source("Team wiki")).queryByRole("button")).not.toBeInTheDocument();
    expect(within(await source("Team wiki")).getByText("Global")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Add team source" })).toBeInTheDocument();

    const confirm = vi.spyOn(window, "confirm").mockReturnValue(false);
    fireEvent.click(within(own).getByRole("button", { name: "Remove Issue tracker" }));
    expect(confirm).toHaveBeenCalledWith(expect.stringContaining("Remove Issue tracker?"));
    expect(fake.calls.filter((c) => c.method === "DELETE")).toHaveLength(0);

    confirm.mockReturnValue(true);
    fireEvent.click(within(own).getByRole("button", { name: "Remove Issue tracker" }));
    expect(await screen.findByText("No sources yet.")).toBeInTheDocument();
    await vi.waitFor(() => expect(screen.getByRole("button", { name: "Add team source" })).toHaveFocus());
  });

  it("gives the focus to the list after a Remove while the Add form is open", async () => {
    let removed = false;
    fakeApi({
      "GET /api/teams/2/knowledge": () => ({ body: removed ? { ...knowledgeTeam, sources: [] } : knowledgeTeam }),
      "DELETE /api/teams/2/knowledge/src-tracker": () => {
        removed = true;
        return { status: 204 };
      },
    });
    vi.spyOn(window, "confirm").mockReturnValue(true);
    renderPart(<KnowledgeSources scope={{ team: 2 }} />, maintainer);
    fireEvent.click(await screen.findByRole("button", { name: "Add team source" }));
    const remove = screen.getByRole("button", { name: "Remove Issue tracker" });
    // A browser gives the focus to the button that is pressed.
    remove.focus();
    fireEvent.click(remove);
    await vi.waitFor(() => expect(screen.getByRole("region", { name: "Team sources" })).toHaveFocus());
  });

  it("leaves the focus in another form when a slow Save or Remove is answered", async () => {
    const answers: ((r: Reply) => void)[] = [];
    const hold = () => new Promise<Reply>((r) => answers.push(r));
    const fake = fakeApi({
      "GET /api/admin/knowledge": { body: knowledgeGlobal },
      "GET /api/teams": { body: [] },
      "PUT /api/admin/knowledge/src-tracker": hold,
      "POST /api/admin/knowledge": hold,
      "DELETE /api/admin/knowledge/src-tracker": hold,
    });
    vi.spyOn(window, "confirm").mockReturnValue(true);
    renderPart(<KnowledgeSources scope="global" />);
    const form = (name: string) => within(screen.getByRole("form", { name }));
    const answer = async (times: number, reply: Reply) => {
      await vi.waitFor(() => expect(answers).toHaveLength(times));
      answers[times - 1](reply);
    };

    // A Save of a saved source, while the person types a new one.
    fireEvent.click(await screen.findByRole("button", { name: "Edit Issue tracker" }));
    fireEvent.click(screen.getByRole("button", { name: "Add source" }));
    fireEvent.click(form("Edit Issue tracker").getByRole("button", { name: "Save" }));
    const newName = form("Add source").getByLabelText("Name");
    newName.focus();
    await answer(1, { body: sourceTracker });
    await vi.waitFor(() => expect(screen.queryByRole("form", { name: "Edit Issue tracker" })).not.toBeInTheDocument());
    expect(screen.getByRole("button", { name: "Edit Issue tracker" })).not.toHaveFocus();
    expect(newName).toHaveFocus();

    // A Save of a new source, while the person changes a saved one.
    fireEvent.click(screen.getByRole("button", { name: "Edit Issue tracker" }));
    fireEvent.change(newName, { target: { value: "Another wiki" } });
    fireEvent.change(form("Add source").getByLabelText("MCP server URL"), { target: { value: "https://mcp.example.com/other" } });
    fireEvent.submit(screen.getByRole("form", { name: "Add source" }));
    const oldName = form("Edit Issue tracker").getByLabelText("Name");
    oldName.focus();
    await answer(2, { status: 201, body: sourceTracker });
    await vi.waitFor(() => expect(screen.queryByRole("form", { name: "Add source" })).not.toBeInTheDocument());
    expect(screen.getByRole("button", { name: "Add source" })).not.toHaveFocus();
    expect(oldName).toHaveFocus();
    fireEvent.click(form("Edit Issue tracker").getByRole("button", { name: "Cancel" }));

    // A Remove, while the person changes another source.
    fireEvent.click(screen.getByRole("button", { name: "Edit Team wiki" }));
    fireEvent.click(screen.getByRole("button", { name: "Remove Issue tracker" }));
    const wikiName = form("Edit Team wiki").getByLabelText("Name");
    wikiName.focus();
    const reads = fake.find("GET", "/api/admin/knowledge").length;
    await answer(3, { status: 204 });
    await vi.waitFor(() => expect(fake.find("GET", "/api/admin/knowledge").length).toBeGreaterThan(reads));
    await vi.waitFor(() => expect(screen.getByRole("button", { name: "Remove Issue tracker" })).toBeEnabled());
    expect(wikiName).toHaveFocus();
  });

  it("opens the form for a new and for a saved source, and Cancel closes it", async () => {
    fakeApi({ "GET /api/teams/2/knowledge": { body: knowledgeTeam } });
    renderPart(<KnowledgeSources scope={{ team: 2 }} />, maintainer);
    fireEvent.click(await screen.findByRole("button", { name: "Add team source" }));
    const add = screen.getByRole("form", { name: "Add team source" });
    expect(within(add).getByLabelText("Name")).toHaveFocus();
    expect(screen.queryByRole("button", { name: "Add team source" })).not.toBeInTheDocument();
    fireEvent.click(within(add).getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("form")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Add team source" })).toHaveFocus();
    fireEvent.click(screen.getByRole("button", { name: "Edit Issue tracker" }));
    const edit = screen.getByRole("form", { name: "Edit Issue tracker" });
    expect(within(edit).getByLabelText("Name")).toHaveFocus();
    expect(within(edit).getByLabelText("MCP server URL")).toHaveValue("https://tracker.example.com/mcp");
    fireEvent.click(within(edit).getByRole("button", { name: "Cancel" }));
    expect(screen.getByRole("group", { name: "Issue tracker" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Edit Issue tracker" })).toHaveFocus();
  });

  it("reads the list again after a Save, and gives the focus back to Edit", async () => {
    let saved = false;
    fakeApi({
      "GET /api/teams/2/knowledge": () => ({
        body: saved ? { ...knowledgeTeam, sources: [{ ...sourceTracker, name: "Renamed tracker" }] } : knowledgeTeam,
      }),
      "PUT /api/teams/2/knowledge/src-tracker": () => {
        saved = true;
        return { body: sourceTracker };
      },
    });
    renderPart(<KnowledgeSources scope={{ team: 2 }} />, maintainer);
    fireEvent.click(await screen.findByRole("button", { name: "Edit Issue tracker" }));
    fireEvent.change(screen.getByLabelText("Name"), { target: { value: "Renamed tracker" } });
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(await source("Renamed tracker")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Edit Renamed tracker" })).toHaveFocus();
  });

  it("closes an open form, and drops its value, when the right to edit is lost", async () => {
    let canEdit = true;
    fakeApi({ "GET /api/teams/2/knowledge": () => ({ body: canEdit ? knowledgeTeam : knowledgeTeamViewer }) });
    const { client } = renderPart(<KnowledgeSources scope={{ team: 2 }} />, maintainer);
    const readAgain = (may: boolean) => {
      canEdit = may;
      return client.invalidateQueries({ queryKey: ["knowledge"] });
    };
    for (const [open, form] of [
      ["Edit Issue tracker", "Edit Issue tracker"],
      ["Add team source", "Add team source"],
    ]) {
      fireEvent.click(await screen.findByRole("button", { name: open }));
      fireEvent.change(screen.getByLabelText("Header value"), { target: { value: "Bearer secret-token-1234" } });
      await readAgain(false);
      await vi.waitFor(() => expect(screen.queryByRole("form", { name: form })).not.toBeInTheDocument());
      expect(screen.queryByRole("button")).not.toBeInTheDocument();
      // With the right back, the form stays closed and takes no focus.
      await readAgain(true);
      expect(await screen.findByRole("button", { name: open })).not.toHaveFocus();
      expect(screen.queryByRole("form")).not.toBeInTheDocument();
    }
  });
});
