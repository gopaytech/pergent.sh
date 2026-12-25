import { fireEvent, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";

import type { KnowledgeConnectView, KnowledgeSourceView } from "./api";
import { KnowledgeForm } from "./KnowledgeForm";
import { fakeApi, type Reply } from "./test/fakeApi";
import { knowledgeConnect, sourceTracker, sourceWiki, teamEmpty, teamPayments } from "./test/fixtures";
import { renderPart } from "./test/renderPart";

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

const secret = "Bearer secret-token-1234";
const type = (label: string | RegExp, value: string, within_?: HTMLElement) =>
  fireEvent.change((within_ ? within(within_) : screen).getByLabelText(label), { target: { value } });
const click = (name: string) => fireEvent.click(screen.getByRole("button", { name }));
const tool = (name: string) => screen.getByRole("group", { name });
const offer = (name: string) => screen.getByRole("checkbox", { name: `Offer ${name}` });
const readOnlyTick = "I checked that this tool only reads";
const descriptionLabel = "Your description (shown to repositories and the model)";
const testLabel = "Type what an MR description would say";
const newURLText = "Type the header value again to use a new URL.";

describe("KnowledgeForm, a new global source", () => {
  it("connects, offers tools with what the server says, and saves the form", async () => {
    let answer: (r: Reply) => void = () => undefined;
    const fake = fakeApi({
      "GET /api/teams": { body: [teamPayments, teamEmpty] },
      "POST /api/admin/knowledge/connect": () => new Promise<Reply>((r) => (answer = r)),
      "POST /api/admin/knowledge": { status: 201, body: sourceWiki },
    });
    const done = vi.fn();
    const { container, client, rerender } = renderPart(<KnowledgeForm scope="global" onClose={done} />);

    expect(screen.getByLabelText("Header name")).toHaveValue("Authorization");
    const value = screen.getByLabelText("Header value");
    expect(value).toHaveAttribute("type", "password");
    expect(value).toHaveAttribute("autocomplete", "new-password");
    expect(value).toHaveAttribute("data-1p-ignore");
    expect(screen.queryByLabelText("Filter tools")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Save" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Test" })).not.toBeInTheDocument();

    type("Name", " Team wiki ");
    type("MCP server URL", " https://mcp.example.com/mcp ");
    type("Header value", secret);
    click("Connect and list tools");
    expect(await screen.findByRole("button", { name: "Connecting…" })).toBeDisabled();
    expect(screen.getByRole("status")).toHaveTextContent("This can take up to 45 seconds.");
    await vi.waitFor(() => expect(fake.find("POST", "/api/admin/knowledge/connect")).toHaveLength(1));
    expect(fake.find("POST", "/api/admin/knowledge/connect")[0].body).toEqual({
      url: "https://mcp.example.com/mcp",
      headerName: "Authorization",
      headerValue: secret,
    });
    answer({ body: knowledgeConnect });

    const about = await screen.findByRole("region", { name: "About this server" });
    expect(about).toHaveTextContent("Wiki MCP Server");
    expect(about).toHaveTextContent("version 1.4.0");
    expect(about).toHaveTextContent("<b>Not bold</b>");
    expect(about).toHaveTextContent("The server wrote this text. The review model never sees it.");
    expect(container.querySelector("a")).toBeNull();
    expect(screen.getByText("3 tools · 2 can be offered")).toBeInTheDocument();

    expect(tool("get_page")).toHaveTextContent("read-only");
    expect(tool("get_page")).toHaveTextContent("Get one page as <i>markdown</i>.");
    expect(tool("read_ticket")).not.toHaveTextContent("read-only");
    expect(offer("delete_page")).toBeDisabled();
    expect(tool("delete_page")).toHaveTextContent("Can't be offered: this tool can change or delete data");
    expect(screen.getByText("Offer only the tools a review needs. Every tool is sent to the model on each review.")).toBeInTheDocument();

    // Enter in the filter does not submit the form.
    expect(fireEvent.keyDown(screen.getByLabelText("Filter tools"), { key: "Enter" })).toBe(false);
    type("Filter tools", "ticket");
    expect(screen.queryByRole("group", { name: "get_page" })).not.toBeInTheDocument();
    expect(tool("read_ticket")).toBeInTheDocument();
    type("Filter tools", "nothing");
    expect(screen.getByText("No tool matches.")).toBeInTheDocument();
    type("Filter tools", "");

    // A tool is a tick, and one more when the server does not call it read-only.
    fireEvent.click(offer("get_page"));
    expect(within(tool("get_page")).getAllByRole("checkbox")).toHaveLength(1);
    expect(within(tool("read_ticket")).getAllByRole("checkbox")).toHaveLength(1);
    fireEvent.click(offer("read_ticket"));
    fireEvent.click(within(tool("read_ticket")).getByRole("checkbox", { name: readOnlyTick }));
    for (const name of ["get_page", "read_ticket"]) expect(within(tool(name)).queryByRole("textbox")).not.toBeInTheDocument();

    expect(
      screen.getByText(
        'Say what is in here, for example "Jira tickets of the platform team. Keys look like PLAT-123. Our site is example.atlassian.net."',
      ),
    ).toBeInTheDocument();
    type(descriptionLabel, "Product docs");
    const teams = screen.getByRole("group", { name: "Teams that may use it" });
    expect(teams).toHaveTextContent(
      "Every team you pick can find anything this account can read. Add a separate source with a narrower account when teams must not see each other's docs.",
    );
    fireEvent.click(await within(teams).findByRole("checkbox", { name: "Platform" }));
    expect(container.querySelector("[style], i")).toBeNull();

    click("Save");
    await vi.waitFor(() => expect(done).toHaveBeenCalled());
    expect(fake.find("POST", "/api/admin/knowledge")[0].body).toEqual({
      url: "https://mcp.example.com/mcp",
      headerName: "Authorization",
      headerValue: secret,
      name: "Team wiki",
      description: "Product docs",
      tools: [
        { name: "get_page", checked: false },
        { name: "read_ticket", checked: true },
      ],
      teams: [teamEmpty.id],
    });
    // The header value is in no query key, and in nothing once the form is gone.
    expect(JSON.stringify(client.getQueryCache().getAll().map((q) => q.queryKey))).not.toContain("secret-token");
    expect(client.getMutationCache().getAll().length).toBeGreaterThan(0);
    rerender(<></>);
    await vi.waitFor(() => expect(client.getMutationCache().getAll()).toHaveLength(0));
  });
});

const teamPath = "/api/teams/2/knowledge";
const edit = (source: KnowledgeSourceView = sourceTracker, done = () => undefined) =>
  renderPart(<KnowledgeForm scope={{ team: 2 }} source={source} onClose={done} />);

describe("KnowledgeForm, a saved source", () => {
  it("shows the saved tools without Connect, and posts nothing for a new URL with no value", async () => {
    const fake = fakeApi({ [`POST ${teamPath}/connect`]: { body: knowledgeConnect }, [`PUT ${teamPath}/src-tracker`]: { body: sourceTracker } });
    const done = vi.fn();
    edit(sourceTracker, done);
    expect(screen.getByLabelText("Name")).toHaveValue("Issue tracker");
    expect(screen.getByLabelText("Header value")).toHaveValue("");
    expect(offer("get_issue")).toBeChecked();
    expect(within(tool("get_issue")).getByRole("checkbox", { name: readOnlyTick })).toBeChecked();
    expect(screen.queryByRole("group", { name: "Teams that may use it" })).not.toBeInTheDocument();
    expect(screen.queryByText(/Every team you pick/)).not.toBeInTheDocument();
    expect(screen.queryByText("Type the header value again.")).not.toBeInTheDocument();

    type("MCP server URL", "https://other.example.com/mcp");
    for (const button of ["Connect and list tools", "Test", "Save"]) {
      click(button);
      expect(screen.getAllByText(newURLText).length).toBeGreaterThan(0);
    }
    expect(screen.getAllByText(newURLText)).toHaveLength(3);
    expect(fake.calls).toHaveLength(0);

    // A typed value takes the messages away, and goes with the id.
    type("Header value", secret);
    expect(screen.queryByText(newURLText)).not.toBeInTheDocument();
    click("Save");
    await vi.waitFor(() => expect(done).toHaveBeenCalled());
    expect(fake.find("PUT", `${teamPath}/src-tracker`)[0].body).toEqual({
      id: "src-tracker",
      url: "https://other.example.com/mcp",
      headerName: "Authorization",
      headerValue: secret,
      name: "Issue tracker",
      description: "",
      // At a new URL the ticks go along. This one was made for the old server.
      tools: [{ name: "get_issue", checked: false }],
      teams: [],
    });
  });

  it("uses the stored value at the stored URL, and shows a refusal near its button", async () => {
    const fake = fakeApi({
      [`POST ${teamPath}/test`]: { status: 400, body: { error: "this server answers without a token; make it require one" } },
      [`PUT ${teamPath}/src-tracker`]: { status: 400, body: { error: "a source with this name exists" } },
    });
    edit();
    type(testLabel, "Fixes AB-1");
    click("Test");
    expect(await screen.findByText("this server answers without a token; make it require one")).toBeInTheDocument();
    expect(fake.find("POST", `${teamPath}/test`)[0].body).toMatchObject({
      id: "src-tracker",
      url: "https://tracker.example.com/mcp",
      headerValue: "",
      tools: [{ name: "get_issue", checked: true }],
      text: "Fixes AB-1",
    });
    click("Save");
    expect(await screen.findByText("a source with this name exists")).toBeInTheDocument();
    expect(screen.getByRole("form", { name: "Edit Issue tracker" })).toBeInTheDocument();
  });

  it("says to type a broken header value again", () => {
    edit({ ...sourceTracker, headerBroken: true });
    expect(screen.getByText("Type the header value again.")).toBeInTheDocument();
    type("Header value", secret);
    expect(screen.queryByText("Type the header value again.")).not.toBeInTheDocument();
  });

  it("keeps the ticks over a Connect, and keeps a tool the server lost until it is unticked", async () => {
    // A tool that is named like a field of every object, and 2 tools whose
    // names were cut to the same one.
    const cut = { name: "long…", description: "", readOnly: true, problem: "this tool's name has more than 200 characters", inputs: [] };
    const listed: KnowledgeConnectView = {
      ...knowledgeConnect,
      tools: [
        { ...knowledgeConnect.tools[0], name: "constructor" },
        cut,
        cut,
        knowledgeConnect.tools[1],
      ],
    };
    const fake = fakeApi({ [`POST ${teamPath}/connect`]: { body: listed }, [`PUT ${teamPath}/src-wiki`]: { body: sourceWiki } });
    const errors = vi.spyOn(console, "error");
    const done = vi.fn();
    edit({ ...sourceWiki, teams: [] }, done);
    click("Connect and list tools");
    await screen.findByRole("region", { name: "About this server" });
    expect(fake.find("POST", `${teamPath}/connect`)[0].body).toEqual({
      id: "src-wiki",
      url: "https://mcp.example.com/mcp",
      headerName: "Authorization",
      headerValue: "",
    });

    const gone = tool("get_page");
    expect(gone).toHaveTextContent("The server no longer has this tool. Untick it to save.");
    expect(offer("get_page")).toBeChecked();
    expect(offer("get_page")).toBeEnabled();
    expect(screen.getAllByRole("group", { name: "long…" })).toHaveLength(2);
    fireEvent.click(offer("constructor"));
    expect(errors).not.toHaveBeenCalled();

    click("Connect and list tools");
    await vi.waitFor(() => expect(fake.find("POST", `${teamPath}/connect`)).toHaveLength(2));
    await vi.waitFor(() => expect(screen.getByRole("button", { name: "Connect and list tools" })).toBeEnabled());
    expect(offer("constructor")).toBeChecked();
    expect(offer("read_ticket")).not.toBeChecked();

    fireEvent.click(offer("get_page"));
    expect(offer("get_page")).not.toBeChecked();
    expect(offer("get_page")).toBeDisabled();
    click("Save");
    await vi.waitFor(() => expect(done).toHaveBeenCalled());
    expect(fake.find("PUT", `${teamPath}/src-wiki`)[0].body).toMatchObject({
      tools: [{ name: "constructor", checked: false }],
    });
  });

  it("can untick a saved tool that has a problem now", async () => {
    const listed: KnowledgeConnectView = {
      ...knowledgeConnect,
      tools: [{ ...knowledgeConnect.tools[2], name: "get_issue" }],
    };
    fakeApi({ [`POST ${teamPath}/connect`]: { body: listed } });
    edit();
    click("Connect and list tools");
    await screen.findByRole("region", { name: "About this server" });
    expect(tool("get_issue")).toHaveTextContent("Can't be offered: this tool can change or delete data. Untick it to save.");
    expect(offer("get_issue")).toBeEnabled();
    fireEvent.click(offer("get_issue"));
    expect(offer("get_issue")).toBeDisabled();
    expect(tool("get_issue")).not.toHaveTextContent("Untick it to save.");
  });
});

const movedText = "The address changed. Connect again to see the tools of this server.";
const addressA = "https://a.example.com/mcp";
const addressB = "https://b.example.com/mcp";
const tick = () => within(tool("get_issue")).getByRole("checkbox", { name: readOnlyTick });

// noAnswer says that the page shows nothing of what a server answered.
function noAnswer() {
  expect(screen.queryByRole("region", { name: "About this server" })).not.toBeInTheDocument();
  expect(screen.queryByText("3 tools · 2 can be offered")).not.toBeInTheDocument();
  expect(screen.queryByRole("group", { name: "read_ticket" })).not.toBeInTheDocument();
}

describe("KnowledgeForm, the answer of a Connect belongs to its address", () => {
  it("counts only at that address, and a failed Connect takes it away", async () => {
    let answer: (r: Reply) => void = () => undefined;
    const path = `${teamPath}/connect`;
    const fake = fakeApi({ [`POST ${path}`]: () => new Promise<Reply>((r) => (answer = r)) });
    renderPart(<KnowledgeForm scope={{ team: 2 }} onClose={() => undefined} />);
    const connect = async (times: number, reply: Reply) => {
      click("Connect and list tools");
      await vi.waitFor(() => expect(fake.find("POST", path)).toHaveLength(times));
      return () => answer(reply);
    };
    type("MCP server URL", addressA);
    type("Header value", secret);

    // The address changes while the server of A has not answered yet.
    const late = await connect(1, { body: knowledgeConnect });
    type("MCP server URL", addressB);
    late();
    expect(await screen.findByText(movedText)).toBeInTheDocument();
    noAnswer();
    expect(screen.getByLabelText(descriptionLabel)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Save" })).toBeInTheDocument();

    type("MCP server URL", ` ${addressA} `);
    expect(screen.getByRole("region", { name: "About this server" })).toBeInTheDocument();
    expect(screen.getByText("3 tools · 2 can be offered")).toBeInTheDocument();
    expect(screen.queryByText(movedText)).not.toBeInTheDocument();

    // After a change of address only the picked tools stay.
    fireEvent.click(offer("get_page"));
    type("MCP server URL", addressB);
    noAnswer();
    expect(screen.getByText(movedText)).toBeInTheDocument();
    expect(offer("get_page")).toBeChecked();
    type("MCP server URL", addressA);
    expect(tool("read_ticket")).toBeInTheDocument();

    const failed = await connect(2, { status: 400, body: { error: "no MCP server answered at this address" } });
    failed();
    expect(await screen.findByText("no MCP server answered at this address")).toBeInTheDocument();
    noAnswer();
    expect(screen.queryByText(movedText)).not.toBeInTheDocument();
    expect(tool("get_page")).toBeInTheDocument();
    expect(screen.getByLabelText(descriptionLabel)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Save" })).toBeInTheDocument();
  });

  it("sends a read-only tick only to the address where it was made", async () => {
    const listed: KnowledgeConnectView = {
      ...knowledgeConnect,
      tools: [{ name: "get_issue", description: "", readOnly: false, problem: "", inputs: [] }],
    };
    const fake = fakeApi({ [`POST ${teamPath}/connect`]: { body: listed }, [`PUT ${teamPath}/src-tracker`]: { body: sourceTracker } });
    const done = vi.fn();
    edit(sourceTracker, done);
    let saves = 0;
    const sent = async () => {
      click("Save");
      saves++;
      await vi.waitFor(() => expect(done).toHaveBeenCalledTimes(saves));
      return (fake.find("PUT", `${teamPath}/src-tracker`)[saves - 1].body as { tools: { checked: boolean }[] }).tools[0].checked;
    };
    // The stored tick is for the stored address.
    type("Header value", secret);
    type("MCP server URL", addressB);
    expect(tick()).not.toBeChecked();
    expect(await sent()).toBe(false);
    type("MCP server URL", sourceTracker.url);
    expect(tick()).toBeChecked();

    // A tick made with the tools of B in view is for B.
    type("MCP server URL", addressB);
    click("Connect and list tools");
    await screen.findByRole("region", { name: "About this server" });
    expect(tick()).not.toBeChecked();
    fireEvent.click(tick());
    expect(await sent()).toBe(true);
    type("MCP server URL", "https://c.example.com/mcp");
    expect(tick()).not.toBeChecked();
    expect(await sent()).toBe(false);
  });
});

describe("KnowledgeForm, errors and ticks over a change", () => {
  it("shows the error of a Connect or a Save only for the address that was asked", async () => {
    fakeApi({
      [`POST ${teamPath}/connect`]: { status: 400, body: { error: "no MCP server answered at this address" } },
      [`PUT ${teamPath}/src-tracker`]: { status: 400, body: { error: "could not check that this server needs the header; try again" } },
    });
    edit();
    type("Header value", secret);
    for (const [button, text] of [
      ["Connect and list tools", "no MCP server answered at this address"],
      ["Save", "could not check that this server needs the header; try again"],
    ]) {
      type("MCP server URL", sourceTracker.url);
      click(button);
      expect(await screen.findByText(text)).toBeInTheDocument();
      type("MCP server URL", "https://other.example.com/mcp");
      expect(screen.queryByText(text)).not.toBeInTheDocument();
      // The text of the field is trimmed, as what is sent.
      type("MCP server URL", ` ${sourceTracker.url} `);
      expect(screen.getByText(text)).toBeInTheDocument();
    }
  });

  it("keeps the read-only tick box when the last tick is taken away before a Connect", async () => {
    let reply: Reply = { body: knowledgeConnect };
    fakeApi({ [`POST ${teamPath}/connect`]: () => reply });
    edit();
    type("Header value", secret);
    click("Connect and list tools");
    await screen.findByRole("region", { name: "About this server" });
    fireEvent.click(offer("read_ticket"));
    const box = () => within(tool("read_ticket")).getByRole("checkbox", { name: readOnlyTick });
    fireEvent.click(box());

    reply = { status: 400, body: { error: "no MCP server answered at this address" } };
    click("Connect and list tools");
    await screen.findByText("no MCP server answered at this address");
    expect(box()).toBeChecked();
    fireEvent.click(box());
    expect(box()).not.toBeChecked();
    fireEvent.click(box());
    expect(box()).toBeChecked();
  });
});

const twoTools: KnowledgeSourceView = {
  ...sourceTracker,
  tools: [
    { ...sourceTracker.tools[0], name: "b_tool" },
    { ...sourceTracker.tools[0], name: "a_tool" },
  ],
};
const bothTools = [
  { name: "b_tool", checked: true },
  { name: "a_tool", checked: true },
];

describe("KnowledgeForm, what a Save sends of the tools", () => {
  const listed: KnowledgeConnectView = {
    ...knowledgeConnect,
    tools: ["new_tool", "a_tool", "b_tool"].map((name) => ({ name, description: "", readOnly: false, problem: "", inputs: [] })),
  };
  // open shows the form of source, and gives a function that saves and returns
  // the body that was sent.
  function open(source: KnowledgeSourceView) {
    let connected: Reply = { body: listed };
    const fake = fakeApi({ [`POST ${teamPath}/connect`]: () => connected, [`PUT ${teamPath}/src-tracker`]: { body: source } });
    const done = vi.fn();
    const { rerender } = edit(source, done);
    let saves = 0;
    const save = async () => {
      click("Save");
      saves++;
      await vi.waitFor(() => expect(done).toHaveBeenCalledTimes(saves));
      return fake.find("PUT", `${teamPath}/src-tracker`)[saves - 1].body as { name: string; tools?: unknown };
    };
    const readAgain = (now: KnowledgeSourceView) => rerender(<KnowledgeForm scope={{ team: 2 }} source={now} onClose={done} />);
    const connectFails = (error: string) => (connected = { status: 400, body: { error } });
    return { save, readAgain, connectFails };
  }
  const connect = async () => {
    click("Connect and list tools");
    await screen.findByRole("region", { name: "About this server" });
  };

  it("leaves the tools out while no tick changed, so a new name needs no server", async () => {
    const { save, readAgain } = open(twoTools);
    type("Name", "Renamed");
    const body = await save();
    expect(body.name).toBe("Renamed");
    expect(body).not.toHaveProperty("tools");

    // A tick that was changed and put back is no change.
    fireEvent.click(offer("b_tool"));
    fireEvent.click(offer("b_tool"));
    expect(await save()).not.toHaveProperty("tools");

    // Another person removed b_tool: a new name does not put it back.
    readAgain({ ...twoTools, tools: [twoTools.tools[1]] });
    expect(offer("b_tool")).toBeChecked();
    expect(await save()).not.toHaveProperty("tools");
  });

  it("leaves the tools of a source of v0.38.0 out without a Connect, so it still needs one", async () => {
    const { save } = open({ ...twoTools, reconnect: true });
    type("Name", "Renamed");
    const body = await save();
    expect(body.name).toBe("Renamed");
    expect(body).not.toHaveProperty("tools");
  });

  it("leaves the tools out when the last Connect failed and no tick changed", async () => {
    const { save, connectFails } = open(twoTools);
    await connect();
    expect((await save()).tools).toEqual(bothTools);
    connectFails("no MCP server answered at this address");
    click("Connect and list tools");
    await screen.findByText("no MCP server answered at this address");
    expect(await save()).not.toHaveProperty("tools");
  });

  it("sends the whole list when a tick changed", async () => {
    const { save } = open(twoTools);
    fireEvent.click(within(tool("a_tool")).getByRole("checkbox", { name: readOnlyTick }));
    expect((await save()).tools).toEqual([bothTools[0], { name: "a_tool", checked: false }]);
    fireEvent.click(offer("a_tool"));
    expect((await save()).tools).toEqual([bothTools[0]]);
    fireEvent.click(offer("b_tool"));
    expect((await save()).tools).toEqual([]);
  });

  it("sends the ticks at a new URL, also when none of them changed", async () => {
    const { save } = open({ ...twoTools, tools: [{ ...twoTools.tools[0], checked: false }] });
    type("Header value", secret);
    type("MCP server URL", addressB);
    expect((await save()).tools).toEqual([{ name: "b_tool", checked: false }]);
  });

  it("sends the same ticks after a Connect, which ends the reconnect of a source of v0.38.0", async () => {
    const { save } = open({ ...twoTools, reconnect: true });
    const text = "Connect and save again to use this source";
    expect(screen.getByText(text)).toBeInTheDocument();
    await connect();
    expect(screen.queryByText(text)).not.toBeInTheDocument();
    for (const name of ["a_tool", "b_tool"]) {
      expect(offer(name)).toBeChecked();
      expect(within(tool(name)).getByRole("checkbox", { name: readOnlyTick })).toBeChecked();
    }
    expect(offer("new_tool")).not.toBeChecked();
    expect((await save()).tools).toEqual(bothTools);
  });
});
