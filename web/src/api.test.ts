import { afterEach, describe, expect, it, vi } from "vitest";

import { ApiError, api, isCSRFError, onGateChange, onUnauthorized, paths, safeHref } from "./api";
import { categoriesText, categoryLabel } from "./securityCategories";
import { fakeApi } from "./test/fakeApi";

afterEach(() => vi.unstubAllGlobals());

describe("paths", () => {
  it("encodes each segment and keeps the project's slashes", () => {
    expect(paths.review("main", "acme/we ird?x", 5)).toBe("/reviews/main/acme/we%20ird%3Fx/5");
    expect(paths.repo("my instance", "acme/sub/widgets#1")).toBe("/repos/my%20instance/acme/sub/widgets%231");
    expect(paths.apiReview("main", "acme/payments", 77)).toBe("/api/reviews/main/acme/payments/77");
    expect(paths.apiRepo("main", "acme/payments")).toBe("/api/repositories/main/acme/payments");
    expect(paths.apiRun("a/b")).toBe("/api/runs/a%2Fb");
  });

  it("builds the limit routes, the config file's entries included", () => {
    expect(paths.apiAdminModelLimit("config-1")).toBe("/api/admin/models/config-1/limit");
    expect(paths.apiAdminModelTeamLimit("m/x", 2)).toBe("/api/admin/models/m%2Fx/team-limits/2");
    expect(paths.apiTeamLimits(2)).toBe("/api/teams/2/limits");
    expect(paths.apiTeamModelLimit(2, "t-qwen")).toBe("/api/teams/2/models/t-qwen/limit");
  });
});

describe("security paths", () => {
  const base = "/api/repositories/main/group/sub/app/security";
  it("keeps the slashes and escapes a # in the project", () => {
    expect(paths.apiRepoSecurity("main", "group/sub/app")).toBe(base);
    expect(paths.apiRepoSecurity("main", "group/su#b/app")).toBe("/api/repositories/main/group/su%23b/app/security");
    expect(paths.apiRepoSecurityFinding("main", "group/sub/app", 7)).toBe(`${base}/findings/7`);
    expect(paths.apiRepoSecurityFindingAction("main", "group/sub/app", 7, "dismiss")).toBe(`${base}/findings/7/dismiss`);
    expect(paths.apiRepoSecurityFindingAction("main", "group/sub/app", 7, "restore")).toBe(`${base}/findings/7/restore`);
    expect(paths.apiRepoSecurityScans("main", "group/sub/app")).toBe(`${base}/scans`);
    expect(paths.apiRepoSecurityScan("main", "group/sub/app", "s/1")).toBe(`${base}/scans/s%2F1`);
    expect(paths.apiRepoSecurityScanSarif("main", "group/sub/app", "s1")).toBe(`${base}/scans/s1/sarif`);
    expect(paths.apiRepoSecurityScanCancel("main", "group/sub/app", "s1")).toBe(`${base}/scans/s1/cancel`);
    expect(paths.apiRepoSecuritySettings("main", "group/sub/app")).toBe(`${base}/settings`);
    expect(paths.apiRepoSecurityChain("main", "group/sub/app")).toBe(`${base}/chain`);
    expect(paths.apiRepoSecurityChainReset("main", "group/sub/app")).toBe(`${base}/chain/reset`);
  });

  it("drops empty filter keys and encodes q", () => {
    expect(paths.apiRepoSecurityFindings("main", "group/sub/app", {})).toBe(`${base}/findings`);
    expect(paths.apiRepoSecurityFindings("main", "group/sub/app", { state: "open", severity: "", rule: undefined, q: "a b&c" })).toBe(
      `${base}/findings?state=open&q=a+b%26c`,
    );
    expect(paths.apiRepoSecurityFindings("main", "group/sub/app", { state: "dismissed", severity: "high", rule: "injection" })).toBe(
      `${base}/findings?state=dismissed&severity=high&rule=injection`,
    );
  });

  it("carries the category in the findings filter", () => {
    expect(paths.apiRepoSecurityFindings("main", "group/sub/app", { state: "open", category: "web-auth" })).toBe(
      `${base}/findings?state=open&category=web-auth`,
    );
    expect(paths.apiRepoSecurityFindings("main", "group/sub/app", { category: "" })).toBe(`${base}/findings`);
  });

  it("builds the Security page path in ?tab=, with a finding or a scan", () => {
    expect(paths.repoSecurity("main", "group/su#b/app")).toBe("/repos/main/group/su%23b/app?tab=security");
    expect(paths.repoSecurity("main", "group/sub/app", {})).toBe("/repos/main/group/sub/app?tab=security");
    expect(paths.repoSecurity("main", "group/sub/app", { finding: 7 })).toBe("/repos/main/group/sub/app?tab=security&finding=7");
    expect(paths.repoSecurity("main", "group/sub/app", { scan: "0b9f2c1e-1111-4222-8333-444455556666" })).toBe(
      "/repos/main/group/sub/app?tab=security&scan=0b9f2c1e-1111-4222-8333-444455556666",
    );
  });
});

describe("security scan paths", () => {
  it("builds the page path", () => {
    expect(paths.securityScans).toBe("/security-scans");
  });

  it("drops empty keys and keeps the cursor", () => {
    expect(paths.apiSecurityScans({ days: 90 })).toBe("/api/security-scans?days=90");
    expect(paths.apiSecurityScans({ state: "", project: undefined, days: 30, team: "" })).toBe("/api/security-scans?days=30");
    expect(paths.apiSecurityScans({ state: "partial", project: "acme/pay ments", days: 7, team: "2", cursor: "c/1" })).toBe(
      "/api/security-scans?state=partial&project=acme%2Fpay+ments&days=7&team=2&cursor=c%2F1",
    );
  });
});

describe("security categories", () => {
  it("says Full for no categories, else the labels", () => {
    expect(categoriesText([])).toBe("Full");
    expect(categoriesText(["obvious", "injection"])).toBe("Obvious things, Injection");
  });

  it("labels other, a key and an unknown key", () => {
    expect(categoryLabel("other")).toBe("Other");
    expect(categoryLabel("web-auth")).toBe("Web and auth");
    expect(categoryLabel("nope")).toBe("nope");
  });
});

describe("safeHref", () => {
  it("keeps only http and https addresses", () => {
    expect(safeHref("https://gitlab.example.com/acme/widgets")).toBe("https://gitlab.example.com/acme/widgets");
    expect(safeHref("http://gitlab.example.com/x")).toBe("http://gitlab.example.com/x");
    expect(safeHref("javascript:alert(1)")).toBeUndefined();
    expect(safeHref("data:text/html,hi")).toBeUndefined();
    expect(safeHref("//evil.example.com")).toBeUndefined();
    expect(safeHref("")).toBeUndefined();
  });
});

describe("api", () => {
  it("sends X-CSRF-Token and a JSON body on writes", async () => {
    const fake = fakeApi({ "PUT /api/repositories/main/acme/payments/settings": { body: { ok: true } } });
    await api.put("/api/repositories/main/acme/payments/settings", { approve: false }, "tok");
    const [call] = fake.calls;
    expect(call.headers.get("X-CSRF-Token")).toBe("tok");
    expect(call.headers.get("Content-Type")).toBe("application/json");
    expect(call.body).toEqual({ approve: false });
  });

  it("throws ApiError with the server's message", async () => {
    fakeApi({ "GET /api/overview": { status: 400, body: { error: "days must be a number" } } });
    const err = await api.get("/api/overview").catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect((err as ApiError).status).toBe(400);
    expect((err as ApiError).message).toBe("days must be a number");
  });

  it("keeps the error body for answers that carry more than a message", async () => {
    fakeApi({ "DELETE /api/x": { status: 409, body: { error: "in use", hidden: 2 } } });
    const err = await api.del("/api/x", "tok").catch((e: unknown) => e);
    expect((err as ApiError).body).toEqual({ error: "in use", hidden: 2 });
  });

  it("tells a CSRF refusal by its code, not its message", async () => {
    fakeApi({
      "PUT /api/a": { status: 403, body: { error: "the token is stale", code: "csrf" } },
      "PUT /api/b": { status: 403, body: { error: "missing or wrong CSRF token" } },
      "PUT /api/c": { status: 400, body: { error: "bad", code: "csrf" } },
    });
    const a = await api.put("/api/a", {}, "tok").catch((e: unknown) => e);
    expect(isCSRFError(a)).toBe(true);
    expect((a as ApiError).message).toBe("the token is stale");
    expect((a as ApiError).code).toBe("csrf");
    expect(isCSRFError(await api.put("/api/b", {}, "tok").catch((e: unknown) => e))).toBe(false);
    expect(isCSRFError(await api.put("/api/c", {}, "tok").catch((e: unknown) => e))).toBe(false);
  });

  it("tells the 401 listeners", async () => {
    fakeApi({ "GET /api/overview": { status: 401, body: { error: "not signed in" } } });
    const seen = vi.fn();
    const off = onUnauthorized(seen);
    await api.get("/api/overview").catch(() => undefined);
    off();
    expect(seen).toHaveBeenCalledTimes(1);
  });

  it("does not tell them when a page probes and expects the 401", async () => {
    fakeApi({ "GET /api/me": { status: 401, body: { error: "ask an admin to add you", code: "not_allowed" } } });
    const seen = vi.fn();
    const off = onUnauthorized(seen);
    const err = await api.probe("/api/me").catch((e: unknown) => e);
    off();
    expect(seen).not.toHaveBeenCalled();
    expect(err).toMatchObject({ status: 401, code: "not_allowed" });
  });
});

describe("gate listeners", () => {
  it("are told of a 403 that says the account is waiting or must change its password", async () => {
    fakeApi({
      "GET /api/a": { status: 403, body: { error: "an admin needs to add you to a team", code: "waiting" } },
      "GET /api/b": { status: 403, body: { error: "change your password first", code: "password_change_required" } },
      "GET /api/c": { status: 403, body: { error: "forbidden" } },
      "GET /api/d": { status: 403, body: { error: "stale", code: "csrf" } },
      "GET /api/e": { status: 401, body: { error: "not signed in", code: "waiting" } },
    });
    const seen = vi.fn();
    const off = onGateChange(seen);
    await api.get("/api/a").catch(() => undefined);
    await api.get("/api/b").catch(() => undefined);
    expect(seen).toHaveBeenCalledTimes(2);
    await api.get("/api/c").catch(() => undefined);
    await api.get("/api/d").catch(() => undefined);
    await api.get("/api/e").catch(() => undefined);
    expect(seen).toHaveBeenCalledTimes(2);
    off();
    await api.get("/api/a").catch(() => undefined);
    expect(seen).toHaveBeenCalledTimes(2);
  });
});
