// The dashboard's JSON API: types mirroring internal/dashboard/view.go and
// a small client. Times are RFC 3339 strings.
//
// Everything the API returns that a person or a model wrote (titles,
// findings, logs, messages) is shown as text only, never as HTML.

import { type UsageKeep, type UsagePeriod, usageKeepQuery } from "./usageState";

export type Platform = "gitlab" | "github";

export type Outcome =
  | "running"
  | "approved"
  | "blocking"
  | "ci_blocked"
  | "draft"
  | "no_blocking"
  | "failed"
  | "superseded"
  | "fell_back"
  | "skipped"
  | "unknown"
  | "waiting";

// TrustMode is how a repository trusts authors: follow_visibility (only a
// public repository is limited to trusted authors), on or off.
export type TrustMode = "follow_visibility" | "on" | "off";

// TrustedAuthor is one user on a repository's allowlist, stored by the
// platform's user ID; an entry without id is looked up by username on save.
export type TrustedAuthor = { id?: number; username: string };

// WaitingView is a change whose review waits for someone with write access to
// start it. reason is "untrusted_author", "trust_check_failed",
// "quota_used_up" (the monthly token quota held it; only an admin starts it) or
// "limit_used_up" (held the same way, and a model limit or a team limit took part).
export type WaitingView = {
  number: number;
  // head is the commit that waits; Start review sends it back.
  head: string;
  title: string;
  author: string;
  webUrl: string;
  since: string;
  reason: "untrusted_author" | "trust_check_failed" | "quota_used_up" | "limit_used_up";
};

// Me is the signed-in account, from GET /api/me: a local admin ("password")
// or an SSO account. role is the account's role and admin says the same as a
// flag. signIn is how the session began; the web signs out of a "jwt" session
// to /signed-out. waiting is a user on no team; waitingUsers, for an admin, is
// how many users wait for one.
export type Me = {
  kind: "password" | "sso";
  username: string;
  email: string;
  role: "admin" | "user";
  signIn: "password" | "oidc" | "jwt";
  admin: boolean;
  waiting: boolean;
  mustChangePassword: boolean;
  waitingUsers: number;
  csrfToken: string;
  // onboardInstances are the instances the session may onboard repositories
  // on from the picker (sorted; never null).
  onboardInstances: string[];
};

export type Role = "admin" | "maintainer" | "viewer";

// SignInOptions is GET /api/sign-in-options: whether the password form is
// shown (on /admin/sign-in), the SSO button when it is set up, and whether a
// proxy signs people in (jwt: no button, a page load starts the session).
export type SignInOptions = { password: boolean; sso?: { label: string } | null; jwt: boolean };

export type StatsView = { reviews: number; approved: number; blocking: number; failed: number };

// ScanStatsView counts the security scans of the period. new and fixed are
// the findings of the period; the open numbers are those of now.
export type ScanStatsView = {
  scans: number;
  complete: number;
  partial: number;
  failed: number;
  open: number;
  openCritical: number;
  openHigh: number;
  new: number;
  fixed: number;
};

export type ReviewSummary = {
  instance: string;
  project: string;
  platform: Platform;
  number: number;
  title: string;
  outcome: Outcome;
  reason: string;
  updatedAt: string;
  webURL: string;
  // attempts is how many attempts the newest review took: more than 1 when
  // it fell back to a backup model.
  attempts: number;
};

// AttentionView is one setup problem of a repository.
export type AttentionView = {
  instance: string;
  project: string;
  kind: string;
  message: string;
  updatedAt: string;
};

// SetupView is the setup checklist of an admin: each item is true once done.
// The overview's setup is null for everyone else and once all four are done.
export type SetupView = { llm: boolean; instance: boolean; skill: boolean; repository: boolean };

export type OverviewView = {
  stats: StatsView;
  scanStats: ScanStatsView;
  recent: ReviewSummary[];
  // The 5 newest security scans of any age, across the repositories the person sees.
  recentScans: SecurityScanListItem[];
  setup: SetupView | null;
};

export type ReviewListView = { items: ReviewSummary[]; nextCursor: string };

export type ReviewHeader = {
  instance: string;
  project: string;
  platform: Platform;
  number: number;
  title: string;
  sourceBranch: string;
  targetBranch: string;
  author?: string;
  webURL: string;
};

export type RunSummary = {
  id: string;
  head: string;
  trigger: "first" | "push" | "retarget" | "rerun";
  outcome: Outcome;
  reason: string;
  createdAt: string;
  durationSeconds: number | null;
};

// Can is what the session may do to a review with the buttons. The server
// computes it as a hint; the routes check again and may still refuse.
export type Can = {
  rerun: boolean;
  dismissBlocking: boolean;
  dismissSuggestion: boolean;
  restore: boolean;
};

// role is the session's role on the repository, "" for one switched off.
export type ReviewDetailView = { header: ReviewHeader; runs: RunSummary[]; role: Role | ""; can: Can };

// RerunStatus is the answer of the re-run routes (202).
export type RerunStatus = "queued" | "already queued" | "nothing failed" | "whole review";

// DismissStatus and RestoreStatus are the answers of the dismiss and restore
// routes (200).
export type DismissStatus = "dismissed" | "already dismissed";
export type RestoreStatus = "restored" | "not dismissed";

// DismissedView is who set a finding aside, and why. by and reason are user
// text.
export type DismissedView = { by: string; reason: string; at: string };

export type FindingView = {
  id: string;
  // fingerprint identifies the finding across runs: what dismiss and restore
  // name.
  fingerprint: string;
  severity: "blocking" | "suggestion";
  title: string;
  file: string;
  line?: number;
  explanation: string;
  suggestedFix: string;
  // dismissed is null for a finding that stands.
  dismissed: DismissedView | null;
};

export type CheckView = { batch: number; section: string; name: string; status: string; detail: string };

export type SkillView = {
  name: string;
  verdict: "no_blocking_issues" | "has_blocking_issues" | "failed";
  // source is "library", "team", the repository folder the skill was read from
  // (".claude/skills"), "repo" for a run from before the folders, or null
  // when it wasn't recorded.
  source: string | null;
  // version is the library skill's version the review used; 0 for a
  // repository skill and for a run that didn't record it.
  version: number;
  // findings are those still standing; dismissed are those set aside.
  findings: FindingView[];
  dismissed: FindingView[];
  checks: CheckView[];
  // compactionNotes are pergent's notes that the context was full and the model
  // continued from a summary, or that pergent could not check; [] for none.
  compactionNotes: string[];
};

export type RunDetailView = {
  run: RunSummary;
  instance: string;
  project: string;
  number: number;
  status: string;
  approved: boolean;
  approvalReason: string;
  pergentVersion: string;
  model: string | null;
  // The provider the run used; null for a run from before it was recorded.
  provider: string | null;
  // The step limit the run had; null for a run from before it was recorded.
  maxTurns: number | null;
  // What an incremental review covered ("Re-reviewed 2 files · 28 carried over
  // from `abc1234`"); empty for a full review.
  incrementalNote: string;
  // The review was started quiet (the repository's Quiet reviews switch, as it
  // was when the review began); false for a run from before it was recorded.
  quiet: boolean;
  // The CI jobs the repository chose, as the run was decided with them; null
  // for a run that has none.
  ciJobs: CIJobResult[] | null;
  // When a run waiting for CI stops waiting; null when it is not waiting.
  ciDeadline: string | null;
  tokens: UsageTokensView;
  files: {
    reviewed: string[];
    skipped: { path: string; rule: string }[];
    notReviewed: { path: string; cause: string }[];
    // rules is the path rule each reviewed file was checked with.
    rules: FileRule[];
  };
  // rulesUsed: the image that reviewed uses path rules (an older one does not).
  rulesUsed: boolean;
  // builtInRulesNote: why the chosen built-in rules were left out of this
  // review; "" when they were not.
  builtInRulesNote: string;
  skills: SkillView[];
  // latestDecided: this is the run dismiss and restore act on (the change's
  // newest published or decided review), the only one that shows dismissals.
  latestDecided: boolean;
  // Where the run's Job is, for admins. The key is absent for everyone else
  // and for a run with no Job. pod is "" before one exists; detail is "" when
  // there is nothing more to say (a scheduler message, for one).
  kubernetes?: { namespace: string; job: string; pod: string; detail: string };
  // entry is the chain entry the run ran on, by the name it had then: its
  // place in the chain in effect (position of length), its source and its
  // team's name ("" for a global entry). null for a run that recorded none.
  entry: RunEntryView | null;
  // attempts are every attempt of the review this run is one of, oldest
  // first, this run included; empty for a review of one attempt.
  attempts: AttemptView[];
  // multiReview is the multi review of a run that was split, or of a later
  // attempt of its judge; the key is absent for any other run.
  multiReview?: RunMultiReviewView;
  // knowledge is what the lookup of docs did for the run; null for a run with
  // no call, no note and no tokens.
  knowledge: RunKnowledgeView | null;
};

// RunMultiReviewView is a multi review on its run's page. off says why it did
// not start (reviewers is then empty and judge null); otherwise one row per
// reviewer, the judge this run judged with (null when it recorded none), and
// the tokens of the whole review (every reviewer attempt and every judge
// run). The merged findings are the run's own result.
export type RunMultiReviewView = {
  off?: string;
  reviewers: ReviewerView[];
  judge: JudgeView | null;
  total: UsageTokensView;
};

export type MemberState = "queued" | "running" | "reported" | "done" | "failed" | "fell_back" | "superseded" | "skipped";

// ReviewerView is one reviewer, by its number (1 to 5): the entry (its name
// in the frozen copy of the chain), model and state of its final attempt,
// why it has no result ("" when it has one, or while it runs), the findings
// of its result, the tokens of all its attempts, and its attempts.
export type ReviewerView = {
  number: number;
  entry: string;
  provider: string;
  model: string;
  state: MemberState;
  skipped: string;
  findings: number;
  in: number;
  out: number;
  cacheRead: number;
  cacheWrite: number;
  reasoning: number;
  unknown: number;
  prompt: number;
  output: number;
  total: number;
  attempts: MemberAttemptView[];
};

// MemberAttemptView is one attempt of a reviewer: the entry it ran on and its
// place in the chain (0 when it never started), the model, its state, and
// why it failed ("" when it did not) at which step. Its log is read by id.
export type MemberAttemptView = {
  id: string;
  entry: string;
  position: number;
  provider: string;
  model: string;
  state: MemberState;
  failure: string;
  step: string;
};

// JudgeView is the judge this run judged with, or noJudge and why; attempts
// is how many judge runs the review has, and in and out their tokens.
export type JudgeView = {
  entry: string;
  provider: string;
  model: string;
  noJudge: boolean;
  reason: string;
  attempts: number;
  in: number;
  out: number;
  cacheRead: number;
  cacheWrite: number;
  reasoning: number;
  unknown: number;
  prompt: number;
  output: number;
  total: number;
};

export type RunEntryView = { name: string; position: number; length: number; source: EntrySource; team: string };

// AttemptView is one attempt of a review. outcome is "fell_back" for one
// dropped for the next entry ("" while it runs); reason is then the class it
// was dropped on, or "judge_failed" for a judge run that crashed.
export type AttemptView = {
  runId: string;
  name: string;
  position: number;
  outcome: Outcome | "";
  reason: MarkClass | "judge_failed" | "";
};

export type LogView = { text: string };

// DiagnosticsView is what was kept of a failed run's Job. podState is for
// admins: the key is absent for everyone else. Either text may be "".
export type DiagnosticsView = { cloneLog: string; podState?: string };

export type RepositoryView = {
  instance: string;
  project: string;
  platform: Platform;
  source: "config" | "dashboard";
  // on is false while the repository is paused (paused) and once it is
  // removed.
  on: boolean;
  paused: boolean;
  last7: { reviews: number; approved: number; failed: number };
  // health is "paused" while it is paused, whatever setup problems are left.
  health: "ok" | "attention" | "paused";
  // ownerTeam is the team that owns the repository; null when none.
  ownerTeam: OwnerTeamView | null;
};

export type SettingView<T> = { value: T; overridden: boolean };

// Link is one link of a repository to another, for the impact check across
// repositories. watched are globs of changed files; none means every change.
// canBlock off makes every finding of the link a suggestion.
export type Link = { target: string; watched: string[]; canBlock: boolean };

// LinkableRepo is a repository the review App reaches, and whether the
// repository being edited may link it. checked false means the rules were not
// applied yet (the reads ran out of time, or one failed): linkable is then
// true and the save checks it. reason says in words why it cannot be linked.
export type LinkableRepo = {
  repo: string;
  visibility: "" | "public" | "internal" | "private";
  checked: boolean;
  linkable: boolean;
  reason: string;
};

// LinkableView is GET /api/admin/linkable: 200 repositories at most, by name.
export type LinkableView = { items: LinkableRepo[]; truncated: boolean };

// CIReport is where a job's report file is: path inside the job's artifacts
// and, on GitHub only, the workflow artifact's name.
export type CIReport = { artifact?: string; path: string };

// CIJob is one CI job a repository chose to read. read is "status", "log" or
// "report"; report is set only for "report".
export type CIJobRead = "status" | "log" | "report";
export type CIJob = { name: string; read: CIJobRead; report?: CIReport; blocksApproval: boolean };

// CIJobs is the ciJobs setting: how long a run waits for the jobs ("30m", from
// 5m to 2h) and the jobs.
export type CIJobs = { wait: string; jobs: CIJob[] };

// CIJobNamesView is GET .../ci-job-names: job or check names seen lately.
export type CIJobNamesView = { names: string[] };

// CIJobResult is one chosen job of a run as it was when the run was decided:
// a snapshot, never any CI text.
export type CIJobResult = {
  name: string;
  result: "passed" | "failed" | "cancelled" | "skipped" | "missing" | "running" | "unreadable";
  // Why a job is unreadable ("no permission" or "error"); absent otherwise.
  reason?: string;
  read: CIJobRead;
  size: number;
  cut: boolean;
  blocks: boolean;
};

// RunBackend is where a run happens: "kubernetes" is a Job, "substrate" is an
// Agent Substrate actor.
export type RunBackend = "kubernetes" | "substrate";

export type RepoSettings = {
  approve: SettingView<boolean>;
  reviewDrafts: SettingView<boolean>;
  inlineFindings: SettingView<boolean>;
  commandsAuthorAndMaintainersOnly: SettingView<boolean>;
  incrementalReviews: SettingView<boolean>;
  learnFromDismissals: SettingView<boolean>;
  quietReviews: SettingView<boolean>;
  // checkDeleted is whether a review reads the lines a change deletes and
  // checks what still uses deleted and renamed files: off unless set. A
  // repository setting only.
  checkDeleted: SettingView<boolean>;
  // ciJobs are the CI jobs a review waits for and reads: none unless set. A
  // repository setting only; overridden while it has any.
  ciJobs: SettingView<CIJobs>;
  // linkedReposEnabled is the impact check across linked repositories: off
  // unless set. linkedRepos are the links, kept while it is off; only an
  // admin gets them (an empty list for anyone else).
  linkedReposEnabled: SettingView<boolean>;
  linkedRepos: SettingView<Link[]>;
  // commentLayout is the comment's blocks as "block:state" entries in order:
  // the default in effect (the admin default, else the built-in layout) while
  // overridden is false.
  commentLayout: SettingView<string[]>;
  failureStatus: SettingView<string>;
  // blockingStatus is "failed" or "neutral": neutral never sets a failed
  // status. Only an admin changes it and failureStatus.
  blockingStatus: SettingView<string>;
  // skills is null for the default list, otherwise the library skills.
  skills: SettingView<string[] | null>;
  // repoSkills are the detected repository skills turned on.
  repoSkills: SettingView<string[]>;
  jobTimeoutSeconds: SettingView<number>;
  maxTurns: SettingView<number>;
  jobMemory: SettingView<string>;
  rerunLimitPerMR: SettingView<number>;
  rerunLimitPerRepo: SettingView<number>;
  // trustedAuthorsOnly is the mode in effect: the repository's own while
  // overridden, else its instance's.
  trustedAuthorsOnly: SettingView<TrustMode>;
  trustedAuthors: SettingView<TrustedAuthor[]>;
  // monthlyTokenQuota is the tokens (all parts) the repository's reviews may
  // use in a UTC month; null is none of its own. Only an admin is sent it.
  monthlyTokenQuota?: SettingView<number | null>;
  // ruleSets is null for the default list, otherwise the library rule sets
  // in match order. builtInRules names the built-in rules chosen, in
  // pergent's order; [] is none (the default).
  ruleSets: SettingView<string[] | null>;
  builtInRules: SettingView<string[]>;
  // Where a run goes. A repository that sets nothing shows "kubernetes", which
  // the page calls Jobs; null is read the same.
  runBackend: SettingView<RunBackend | null>;
};

export type RepositoryDetailView = {
  repo: RepositoryView;
  // webURL is the repository's page on the platform; "" when unknown.
  webURL: string;
  settings: RepoSettings;
  // substrateAvailable is whether an admin has turned Substrate on.
  substrateAvailable: boolean;
  attention: AttentionView[];
  // role is the session's role on this repository.
  role: Role;
  // waiting are the changes waiting for someone to start their review.
  waiting: WaitingView[];
  // instanceTrustedAuthorsOnly is the instance's mode, which the repository
  // follows unless it sets its own.
  instanceTrustedAuthorsOnly: TrustMode;
  // model is "provider / model" of position 1 of the model chain in effect
  // (GET .../chain has the chain); "" when the chain is empty or that entry
  // was removed. Never a base URL or key.
  model: string;
  // multiReview is the repository's multi review: on with reviewers 2 to 5
  // (GET .../reviewers), the count of reviewers and the judge's name.
  multiReview: MultiReviewView;
  // quota is this month's tokens against the quotas; null for anyone but an
  // admin, and when the usage could not be read.
  quota: QuotaView | null;
  // graph is the Code graph switch and the stored graph's status.
  graph: GraphView;
  // builtInRulesOff is why reviews leave chosen built-in rules out
  // (jobs.image can't load only those); "" when they load them.
  builtInRulesOff: string;
  // teamSkills are the owner team's skills the skill list may name as
  // team:<name>; empty with no owner team. canSetTeamSkills: the session may
  // change the team: entries (an admin, or a maintainer of the owner team).
  teamSkills: TeamSkillOption[];
  canSetTeamSkills: boolean;
  // ownerTeam is the team that owns the repository; null when none.
  ownerTeam: OwnerTeamView | null;
  // actions are the owner-team buttons the session may use now.
  actions: RepoActionsView;
  // coveringTeams are the names of the teams other than the owner team that
  // list the repository themselves, which a Remove takes it from. [] unless
  // the session may remove it.
  coveringTeams: string[];
};

// RepoActionsView says which of Pause, Resume, Remove and Release ownership
// the session may use on a repository now.
export type RepoActionsView = { pause: boolean; resume: boolean; remove: boolean; release: boolean };

// GraphView is a repository's Code graph: the switch, whether the install
// keeps graphs (available), and the stored graph (commit "" is none yet), the
// build under way and the last build's error. Never the graph itself.
export type GraphView = {
  enabled: boolean;
  available: boolean;
  branch: string;
  commit: string;
  builtAt: string | null;
  sizeBytes: number;
  nodes: number;
  edges: number;
  building: "" | "queued" | "running";
  error: string;
  failedAt: string | null;
};

// QuotaUseView is the tokens used this UTC month against a quota (limit null:
// there is none); QuotaView has the repository's and its instance's.
export type QuotaUseView = { used: number; limit: number | null };
export type QuotaView = { repository: QuotaUseView; instance: QuotaUseView };

// --- security scans (GET .../security and its routes) ---
//
// The texts of a scan and of a finding are the model's or the platform's: show
// them as text only, never as HTML. codeUrl is checked with safeHref.

export type SecurityState = "queued" | "running" | "complete" | "partial" | "failed";

// SecurityMode is how a scan starts: from scratch, or from an earlier scan.
export type SecurityMode = "fresh" | "continue";

// CategoryKey is one of the 18 scan categories, in contract order. "other" is
// never one of them: it is only the category of a finding that matches none.
export type CategoryKey =
  | "injection"
  | "access-control"
  | "resource-file"
  | "crypto-secrets"
  | "business-logic"
  | "feature-abuse"
  | "chained"
  | "obvious"
  | "web-auth"
  | "client-side"
  | "cloud-deployment"
  | "supply-chain"
  | "ai-llm"
  | "data-isolation"
  | "protocols-rpc"
  | "resource-exhaustion"
  | "memory-safety"
  | "desktop-mobile";

// SecurityScanRefView names a scan: its id and its number in the repository.
export type SecurityScanRefView = { id: string; number: number };
export type Severity = "critical" | "high" | "medium" | "low";
export type FindingState = "open" | "dismissed" | "fixed";
export type DismissReason = "false_positive" | "wont_fix" | "used_in_tests" | "mitigated" | "acceptable_risk";

export const dismissReasonText: Record<DismissReason, string> = {
  false_positive: "false positive",
  wont_fix: "won't fix",
  used_in_tests: "used in tests",
  mitigated: "mitigated",
  acceptable_risk: "acceptable risk",
};

// SecurityCountsView counts the open findings by severity, and the open ones
// that need a person to check them.
export type SecurityCountsView = {
  critical: number;
  high: number;
  medium: number;
  low: number;
  needsValidation: number;
};

// SecurityStartView is what the Start scan confirm box shows. model is "" when
// no chain entry can be used. lastTokens and lastSeconds (the newest complete
// scan) are null with none. stepsFromSkill: no step limit is set. scopeOff is
// why categories and Continue are off ("" when they are on). continueFrom is
// the scan a Continue would start from (null with none, or when scopeOff is
// set). defaultMode is "continue" only when continueFrom is the newest ended
// scan and it is partial; else "fresh".
export type SecurityStartView = {
  model: string;
  maxSteps: number;
  subagentMaxSteps: number;
  stepsFromSkill: boolean;
  // Each limit alone: its own setting is unset, so its number is the skill's.
  maxStepsFromSkill: boolean;
  subagentMaxStepsFromSkill: boolean;
  timeoutSeconds: number;
  lastTokens: number | null;
  lastSeconds: number | null;
  scopeOff: string;
  continueFrom: SecurityScanRefView | null;
  defaultMode: SecurityMode;
};

export type SecurityCoverageView = { done: number; planned: number };

// SecurityCompactionView is how many times the scan's context was full and the
// model continued from a summary. unread: pergent could not check, so count
// can be too low.
export type SecurityCompactionView = { count: number; unread: boolean };

// SecurityScanView is one security scan. reason says why it is partial or
// failed ("cancelled" for a cancelled one). A time not reached is null.
// usageSource is "stats", "stats_poll" or "stream" (a string: more may come);
// "" with no usage. hasSarif: the scan still keeps its SARIF. categories are
// the category keys the scan covers (empty: a full scan); continuedFrom is the
// scan a Continue started from (null with none, or when that scan is gone);
// continueNote says what a Continue did when it did not go as asked ("" for
// none), shown as plain text. compaction is null when the scan did not report
// it.
export type SecurityScanView = {
  id: string;
  number: number;
  state: SecurityState;
  reason: string;
  startedBy: string;
  queuedAt: string;
  startedAt: string | null;
  finishedAt: string | null;
  durationSeconds: number | null;
  branch: string;
  commit: string;
  model: string;
  skillName: string;
  skillCommit: string;
  skillUpdated: boolean;
  coverage: SecurityCoverageView | null;
  tokens: UsageTokensView | null;
  usageSource: string;
  newCount: number;
  fixedCount: number;
  hasSarif: boolean;
  cancelRequested: boolean;
  categories: CategoryKey[];
  mode: SecurityMode;
  continuedFrom: SecurityScanRefView | null;
  continueNote: string;
  compaction: SecurityCompactionView | null;
};

// SecurityView is GET .../security. startOff is why Start scan is off ("" when
// it is on). running is the queued or running scan, last the newest that ended.
export type SecurityView = {
  canStart: boolean;
  startOff: string;
  canManage: boolean;
  running: SecurityScanView | null;
  last: SecurityScanView | null;
  counts: SecurityCountsView;
  start: SecurityStartView;
};

export type SecurityScansView = { scans: SecurityScanView[] };

// SecurityScanListItem is one scan of the list across repositories: its
// repository, the scan, and the open findings whose last scan it is.
export type SecurityScanListItem = {
  instance: string;
  project: string;
  scan: SecurityScanView;
  open: SecurityCountsView;
};

// SecurityScanListView is GET /api/security-scans: 50 scans at most, newest
// first. nextCursor, when not "", is passed as cursor for the next page.
export type SecurityScanListView = { items: SecurityScanListItem[]; nextCursor: string };

// SecurityFindingRowView is one finding in a list. ruleId is the skill's
// attack class (such as "injection"), not a CWE; cwe is set only when a rule
// tag is CWE-<n>, else "".
export type SecurityFindingRowView = {
  id: number;
  state: FindingState;
  severity: Severity;
  ruleId: string;
  cwe: string;
  title: string;
  file: string;
  startLine: number;
  needsValidation: boolean;
  firstSeenAt: string;
  firstScan: number;
  // The category key of the rule: a CategoryKey, or "other".
  category: string;
};

// SecurityScanDetailView is GET .../security/scans/{id}. log is the redacted
// tail of the Job's log ("" when none was kept); new and fixed hold at most
// 1000 findings each. early is null unless the scan runs and sent an update;
// a pod of an older release leaves it out.
export type SecurityScanDetailView = {
  scan: SecurityScanView;
  log: string;
  new: SecurityFindingRowView[];
  fixed: SecurityFindingRowView[];
  early?: SecurityEarlyView | null;
};

// SecurityEarlyView is what a running scan found so far, at most 1000
// findings, and when its newest update came.
export type SecurityEarlyView = { updatedAt: string; findings: SecurityEarlyFindingView[] };

// SecurityEarlyFindingView is one finding of an update. It has no id, because
// it is not in the findings list yet.
export type SecurityEarlyFindingView = {
  severity: Severity;
  title: string;
  file: string;
  startLine: number;
  description: string;
  needsValidation: boolean;
};

// SecurityFindingsView is GET .../security/findings. truncated: more than 1000
// matched.
export type SecurityFindingsView = { findings: SecurityFindingRowView[]; truncated: boolean };

export type SecurityDismissalView = { reason: DismissReason; comment: string; by: string; at: string };

// SecurityEventView is one thing that happened to a finding. kind is "found",
// "reopened", "fixed", "dismissed" or "restored"; scan is 0 for a person's act.
export type SecurityEventView = {
  kind: string;
  scan: number;
  actor: string;
  reason: string;
  comment: string;
  at: string;
};

// SecurityFindingView is GET .../security/findings/{id}. codeUrl is "" or an
// http(s) link to the line.
export type SecurityFindingView = {
  finding: SecurityFindingRowView;
  description: string;
  exploit: string;
  fixHint: string;
  confidence: string;
  tags: string[];
  codeUrl: string;
  dismissal: SecurityDismissalView | null;
  history: SecurityEventView[];
  canManage: boolean;
};

// The body of POST .../findings/{id}/dismiss.
export type SecurityDismissBody = { reason: DismissReason; comment: string };

export type SecurityDefaultsView = { maxSteps: number; subagentMaxSteps: number; timeoutSeconds: number };

// SecuritySettingsView is GET and PUT .../security/settings. A null scan
// setting means the default in defaults.
export type SecuritySettingsView = {
  maxSteps: number | null;
  subagentMaxSteps: number | null;
  timeoutSeconds: number | null;
  findingsInReviews: boolean;
  defaults: SecurityDefaultsView;
  canEdit: boolean;
};

// The body of PUT .../security/settings. A null step limit or timeout means
// the default; a missing findingsInReviews is left as it is.
export type SecuritySettingsRequest = {
  maxSteps: number | null;
  subagentMaxSteps: number | null;
  timeoutSeconds: number | null;
  findingsInReviews?: boolean | null;
};

// The findings list filter. Rule is the attack class (ruleId); category is a
// category key or "other". An empty or missing key is left out of the query.
export type SecurityFilter = { state?: string; severity?: string; rule?: string; category?: string; q?: string };

// The filter of the Security scans list: state, repository (project, a path),
// period in days, team and the page cursor. An empty or missing key is left out.
export type SecurityScansFilter = { state?: string; project?: string; days: number; team?: string; cursor?: string };

// --- readiness (GET .../readiness) ---
//
// Every path, reason, skill name and error below comes from a scan Job: it is
// shown as text only, never as HTML and never in a link.

// ScanView is one readiness scan. state is "queued", "running", "done" or
// "failed". startedBy is "switch-on", "upgrade" or who asked ("alice (gitlab
// main)"). branch and commit are "" until the scan read them; error is why
// a failed scan couldn't scan the files; finishedAt is null until it ends.
export type ScanView = {
  id: string;
  state: "queued" | "running" | "done" | "failed";
  startedBy: string;
  branch: string;
  commit: string;
  error: string;
  queuedAt: string;
  finishedAt: string | null;
};

// "unknown" is "Couldn't check": it is never shown as passed.
export type ChecklistState = "passed" | "warning" | "missing" | "unknown";

// NoiseFile is a file a review reads that looks generated, vendored or very
// large; skills are the skills whose exclude would drop it.
export type NoiseFile = { path: string; why: string; size: number; skills?: string[] };

// ChecklistItem is one line of the checklist. why and fix are empty for a
// passed item; list, noise and more are left out when empty.
export type ChecklistItem = {
  key: string;
  state: ChecklistState;
  reason: string;
  why: string;
  fix: string;
  list?: string[];
  noise?: NoiseFile[];
  more?: number;
};

export type ChecklistSection = { key: string; items: ChecklistItem[] };

// BuiltInFit is a built-in rule and how many scanned files its globs match.
export type BuiltInFit = { name: string; files: number };

// Checklist is built from the latest finished scan; suggested names library
// skills that fit the files and are not turned on, budget the bytes of skills
// plus instructions. suggestedBuiltInRules are the built-in rules that match
// files and are not chosen, most files first.
export type Checklist = {
  sections: ChecklistSection[];
  suggested: string[];
  budget: number;
  suggestedBuiltInRules: BuiltInFit[];
};

// ReadinessView is the readiness part of the Setup tab. latest is the latest finished scan,
// active the queued or running one; checklist is null until a scan has
// finished. applyBase is today's library skill list: "Use these skills" saves
// it plus the ticked suggestions. applyBuiltInBase is the built-in rules
// chosen now: "Use these built-in rules" saves it plus the ticked ones.
export type ReadinessView = {
  latest: ScanView | null;
  active: ScanView | null;
  checklist: Checklist | null;
  canScan: boolean;
  configRepo: boolean;
  followsDefaults: boolean;
  applyBase: string[];
  applyBuiltInBase: string[];
};

// PastDismissalView is a finding whose dismissals teach the repository's reviews
// (GET .../past-dismissals, maintainers and admins). by, at and number are of the
// dismissal shown; number is its change. The text is what people wrote.
export type PastDismissalView = {
  skill: string;
  severity: "blocking" | "suggestion";
  file: string;
  title: string;
  reason: string;
  by: string;
  at: string;
  number: number;
  fingerprint: string;
};

// SkillResultView is what became of the findings of one skill at one severity
// decided in the window (GET .../skill-results?days=30|90, anyone who can see
// the repository). Raised, fixed, open and wentAway count merged changes;
// dismissed also counts closed ones, so raised can be less than the columns'
// sum. addressed is fixed over raised as a whole percent, null under 10 raised.
// editedAt is set when the window holds more than one version of the skill.
export type SkillResultView = {
  skill: string;
  severity: "blocking" | "suggestion";
  raised: number;
  fixed: number;
  dismissed: number;
  open: number;
  wentAway: number;
  addressed: number | null;
  editedAt: string | null;
};

// SkillTokensView is the tokens one skill used on the changes the Skill
// results tab counts (GET .../skill-results/tokens?days=30|90, admins only;
// read by the Skill results tab). Rows come by skill; [] when none recorded.
export type SkillTokensView = { skill: string; tokens: UsageTokensView };

// UsageTokensView is tokens used, all 5 parts: prompt is in + cacheRead +
// cacheWrite, output is out + reasoning, total is prompt + output. unknown
// counts the rows that lack a cache or reasoning count, which is then unknown,
// never zero: a review and skill whose pergent did not report it, or a
// knowledge base lookup or Test whose provider reported no usage for a request.
export type UsageTokensView = {
  in: number;
  out: number;
  cacheRead: number;
  cacheWrite: number;
  reasoning: number;
  unknown: number;
  prompt: number;
  output: number;
  total: number;
};

// UsageDayView is one UTC day's usage (day is YYYY-MM-DD).
export type UsageDayView = { day: string; tokens: UsageTokensView };

// UsageRepositoryRowView is one repository of the usage overview. A
// repository removed since (or on a removed instance) keeps its usage but has
// no detail page; a paused one has its page.
export type UsageRepositoryRowView = {
  instance: string;
  project: string;
  switchedOn: boolean;
  // paused is true for a repository that is paused now: it still has its page.
  paused: boolean;
  tokens: UsageTokensView;
  reviews: number;
  // globalTokens and teamTokens split its tokens (all parts) by whose key
  // paid: the global entries' or the teams' own.
  globalTokens: number;
  teamTokens: number;
};

// UsageTenantView is one tenant of an API client in the usage overview;
// tenant is "" for reviews asked for with no tenant.
export type UsageTenantView = { tenant: string; tokens: UsageTokensView; reviews: number };

// UsageClientView is one API client of the usage overview, with its busiest
// tenants. moreTenants counts the tenants with usage that tenants leaves out.
export type UsageClientView = {
  name: string;
  tokens: UsageTokensView;
  reviews: number;
  tenants: UsageTenantView[];
  moreTenants: number;
};

// UsageOverviewView is GET /api/admin/usage?days=N (admins), read by the
// Usage page. tokens covers the repositories, the clients and tests. tests is
// what the Tests of knowledge sources used: they belong to no repository, and
// are no reviews.
export type UsageOverviewView = {
  days: number;
  tokens: UsageTokensView;
  tests: UsageTokensView;
  reviews: number;
  daily: UsageDayView[];
  repositories: UsageRepositoryRowView[];
  clients: UsageClientView[];
  // models is what each model used over every review, busiest first.
  models: UsageNamedView[];
};

// UsageNamedView is one skill or model of a repository's usage. failed is
// the runs in which a skill failed; for a model it is always 0.
export type UsageNamedView = { provider: string; name: string; tokens: UsageTokensView; runs: number; failed: number };

// UsageMRView is one merge request of a repository's usage.
export type UsageModelView = { provider: string; model: string };
export type UsageMRView = {
  iid: number;
  title: string;
  webURL: string;
  tokens: UsageTokensView;
  reviews: number;
  models: UsageModelView[];
};

// UsageWastedView is the tokens of skills that failed, and apart from them
// those of re-runs someone asked for. A skill that failed in a re-run is in
// both, so the two never add up. noResult and superseded count reviews whose
// tokens are unknown.
export type UsageWastedView = {
  failed: UsageTokensView;
  reruns: UsageTokensView;
  rerunCount: number;
  noResult: number;
  superseded: number;
};

// UsageOutlierView is a review that used more than three times its kind's
// median.
export type UsageOutlierView = { runID: string; iid: number; incremental: boolean; total: number; at: string };

// UsageRepositoryView is GET /api/repositories/{instance}/{project}/usage
// ?days=N (admins), read by the repository Usage page. A median is null when
// there was no review of that kind.
export type UsageRepositoryView = {
  days: number;
  daily: UsageDayView[];
  skills: UsageNamedView[];
  models: UsageNamedView[];
  mergeRequests: UsageMRView[];
  wasted: UsageWastedView;
  fullMedian: number | null;
  incrementalMedian: number | null;
  outliers: UsageOutlierView[];
  platform: Platform;
  // reviews counts the runs that left usage in the period.
  reviews: number;
  // webURL is the repository's page on the platform; "" when unknown.
  webURL: string;
  // moreMergeRequests is true when more merge requests used tokens than mergeRequests lists.
  moreMergeRequests: boolean;
  // globalTokens and teamTokens split its tokens (all parts) by whose key
  // paid, as on the overview's row.
  globalTokens: number;
  teamTokens: number;
};

// SettingsUpdate is the body of PUT .../settings: only the keys to change;
// null resets one to its default.
export type SettingsUpdate = Partial<{
  approve: boolean | null;
  reviewDrafts: boolean | null;
  inlineFindings: boolean | null;
  commandsAuthorAndMaintainersOnly: boolean | null;
  incrementalReviews: boolean | null;
  learnFromDismissals: boolean | null;
  quietReviews: boolean | null;
  checkDeleted: boolean | null;
  // null (or no jobs) clears the CI jobs.
  ciJobs: CIJobs | null;
  // Admins only: the server refuses a maintainer's save that carries either.
  linkedReposEnabled: boolean | null;
  linkedRepos: Link[] | null;
  commentLayout: string[] | null;
  // Admins only, both: the server refuses a maintainer's save that carries either.
  failureStatus: string | null;
  blockingStatus: string | null;
  skills: string[] | null;
  repoSkills: string[] | null;
  jobTimeoutSeconds: number | null;
  maxTurns: number | null;
  jobMemory: string | null;
  rerunLimitPerMR: number | null;
  rerunLimitPerRepo: number | null;
  trustedAuthorsOnly: "on" | "off" | null;
  trustedAuthors: TrustedAuthor[] | null;
  // Admins only, like the two above: tokens per UTC month, or null for none.
  monthlyTokenQuota: number | null;
  ruleSets: string[] | null;
  // The built-in rules chosen, by name; null or [] is none.
  builtInRules: string[] | null;
  // A maintainer may set this; null is the same as "kubernetes".
  runBackend: RunBackend | null;
}>;

// InputSkill is one skill of the set a review would run. source is
// "library", "team" or the repository folder; with a problem the review would fail on
// the skill and source and content are empty. url is a repository skill's file
// on the platform ("" for a library skill). A team skill's content is empty
// unless the session is an admin or a member of the owner team.
export type InputSkill = {
  name: string;
  source: string;
  folder: string;
  version: number;
  content: string;
  url: string;
  problem?: string;
};

// DetectedSkill is a skill found in a repository folder that runs only when
// turned on. name is the file or folder name when there is a problem.
export type DetectedSkill = { name: string; folder: string; problem?: string; on: boolean };

export type InputsView = {
  branch: string;
  skills: InputSkill[];
  detected: DetectedSkill[];
  instructions: string;
  // rules is the path rule list a review of the default branch would get.
  rules: RulesView;
};

// FileRule is the rule a reviewed file was checked with: "repo:<glob>",
// "dashboard:<set>:<glob>" or "built-in:<name>".
export type FileRule = { path: string; rule: string };

// RuleEntry is one entry of a rule list; source is "repo" or
// "dashboard:<set>", rule is "" for an off entry.
export type RuleEntry = { source: string; path: string; off: boolean; rule: string };

// RulesView is a review's rule list; problem is why a review would fail on
// its rules (entries is then empty).
// builtIn names the built-in rules the repository chose; [] for none.
// builtInEntries is each chosen built-in rule with its globs and text, in
// pergent's order. Both are read at each request, not kept 5 minutes.
export type RulesView = { builtIn: string[]; builtInEntries: BuiltInRule[]; entries: RuleEntry[]; problem: string };

// RuleSet is one rule set of the library; source "config" is the config
// file's, read-only here (version 0).
export type RuleSet = {
  name: string;
  version: number;
  updatedAt: string;
  entries: number;
  source: "dashboard" | "config";
  inDefaults: boolean;
};

// RuleSetDetail is a rule set with its text and the editor's notes.
export type RuleSetDetail = RuleSet & { content: string; notes: string[] };

// RuleSetWritten answers a save: the new version and the notes on the text.
export type RuleSetWritten = { version: number; notes: string[] };

// BuiltInRule is one of pergent's built-in path rules: its globs in match
// order (a {a,b} glob is already split) and its text once (BuiltInRuleView).
export type BuiltInRule = { name: string; paths: string[]; rule: string };

// skillBudget is what a review takes of library skill text, in bytes
// (inputs.ConfigMapLimit): saving a list over it is refused.
export const skillBudget = 900 * 1024;

// SkillSource is where an installed skill came from (SkillSourceView).
// hidden: the repository is private to the viewer, so repo is not sent and
// the page says "a private repository on <instance>". A url is public.
export type SkillSource = {
  kind: "instance" | "url";
  instance?: string;
  repo?: string;
  url?: string;
  // path is the skill's file in the source; never sent with hidden.
  path?: string;
  ref: string;
  commit: string;
  hidden?: boolean;
};

// LibrarySkill is one skill of the library without its text (LibrarySkillView).
// source is null for a skill written in the dashboard; updatedBy is sent to
// admins only; size is bytes.
export type LibrarySkill = {
  name: string;
  version: number;
  size: number;
  updatedAt: string;
  inDefaults: boolean;
  source: SkillSource | null;
  updatedBy?: string;
};

// SkillVersion is one saved version; actor is sent to admins only.
export type SkillVersion = { version: number; at: string; actor?: string; commit: string };

// SkillDetail is GET /api/skills/{name}: the skill with its text and its
// versions, newest first. The text is shown as plain text only.
export type SkillDetail = LibrarySkill & { content: string; versions: SkillVersion[] };

export type SkillVersionDetail = SkillVersion & { content: string };

// SkillInUse is the body of the 409 a delete gets while repositories or the
// default list name the skill.
export type SkillInUse = {
  error: string;
  repositories: { instance: string; project: string }[];
  inDefaults: boolean;
};

// FetchedSkill is one skill a read of a git source found (FetchedSkillView):
// size is bytes (0 when the text was not kept), problem says why it can't be
// installed, taken that a skill of that name is in the library already.
export type FetchedSkill = { name: string; path: string; size: number; problem?: string; taken: boolean };

// SkillUpdate is one installed skill in a check for updates. state is
// "changed", "same", "removed at the source" or "renamed at the source";
// problem says why it can't be updated. current and fetched are the two
// texts, shown as text only.
export type SkillUpdate = {
  name: string;
  path: string;
  state: string;
  problem?: string;
  version: number;
  current: string;
  fetched: string;
};

// SkillFetch is GET /api/admin/skill-fetches/{id} (SkillFetchView): a read of
// a git source. status is "running", "done" or "failed" (error says why);
// skills are what an install read found, updates what a check for updates
// matched with the installed skills.
export type SkillFetch = {
  id: string;
  status: "running" | "done" | "failed";
  commit: string;
  error: string;
  purpose: "install" | "update";
  instance?: string;
  repo?: string;
  url?: string;
  ref: string;
  fromRef?: string;
  path: string;
  skills: FetchedSkill[];
  updates: SkillUpdate[];
};

// SkillScope is where a skill page works: the global library (no team) or one
// team's skills.
export type SkillScope = { team?: number };

// SkillFetchResult is the answer for one name of an install or an update.
export type SkillFetchResult = { name: string; ok: boolean; error?: string };

// Approver is who approves for an instance: a second App, the review App
// itself, or a bot user's token.
export type Approver = "app" | "review_app" | "review_bot" | "token";

// SecretView says whether a secret is set and when it last changed; the
// value is never sent. updatedAt is null for a secret from the config's
// environment.
export type SecretView = { set: boolean; updatedAt: string | null };

// CommentFooterView is the text at the bottom of every review comment. note
// is what an admin set; "" means default is used.
export type CommentFooterView = { note: string; default: string };

// SecurityScansSwitchView says whether security scans can start (off means no
// repository can start one) and how many run at the same time. maxRunningSet
// is false while maxRunning follows configMaxRunning, the config file's value.
export type SecurityScansSwitchView = { enabled: boolean; maxRunning: number; maxRunningSet: boolean; configMaxRunning: number };

// DefaultsView is the settings a repository switched on in the browser gets
// when it sets none (jobMemory "" is none).
export type DefaultValues = {
  approve: boolean;
  reviewDrafts: boolean;
  inlineFindings: boolean;
  commandsAuthorAndMaintainersOnly: boolean;
  incrementalReviews: boolean;
  learnFromDismissals: boolean;
  quietReviews: boolean;
  // Whether a repository that sets none has the impact check across its
  // linked repositories on. Links are per repository.
  linkedReposEnabled: boolean;
  // The comment's blocks as "block:state" entries in order; the built-in
  // layout until one is saved.
  commentLayout: string[];
  failureStatus: string;
  blockingStatus: string;
  jobTimeoutSeconds: number;
  maxTurns: number;
  jobMemory: string;
  // The most re-runs (buttons and comments) per merge request, and per
  // repository, in a UTC day: 1 to 1000.
  rerunLimitPerMR: number;
  rerunLimitPerRepo: number;
};

export type DefaultsView = DefaultValues & {
  // ruleSets is the default rule-set list, in match order. Empty means none.
  ruleSets: string[];
  // skills is the default list: the library skills a repository reviews when
  // its own skills setting is null. Empty means none.
  skills: string[];
  // config is what the config file gives (jobs.* and the built-in defaults),
  // before anything saved here.
  config: DefaultValues;
  // pinned says, by key, which defaults were saved here and so no longer
  // follow the config.
  pinned: Record<string, boolean>;
};

// RepoRef names a repository by instance and project.
export type RepoRef = { instance: string; project: string };

// ModelAdminView is one entry of the list of models (GET /api/admin/models).
// source is "config" (read-only, ID "config", or "config-1" on for the
// config's fallbacks) or "dashboard". default is the
// entry reviews use when a repository names none; while the config file has
// an llm: block, that is its entry alone. The key is only whether it is set.
// repositories are those that name the entry.
export type ModelAdminView = {
  id: string;
  // name is unique among global entries; it reaches the MR comment after a
  // fallback.
  name: string;
  provider: string;
  model: string;
  baseURL: string;
  // contextWindow and maxOutput are tokens, whole numbers, set both or
  // neither (null: opencode's own value).
  contextWindow: number | null;
  maxOutput: number | null;
  // compaction lets the model summarize a full context and continue.
  compaction: boolean;
  source: "config" | "dashboard";
  default: boolean;
  // teamsMayUse lets team chains name the entry.
  teamsMayUse: boolean;
  key: SecretView;
  // noKey is an entry that needs no key: it has a base URL and runs with none.
  noKey: boolean;
  repositories: RepoRef[];
  // usedIn labels every model list that names it ("global review models", "team
  // Payments", "main/acme/payments").
  usedIn: string[];
  mark: MarkView | null;
  // limit is the model limit, tokens per UTC month on every instance and
  // repository (null: none), and used the entry's tokens this month.
  limit: number | null;
  used: number;
  // teamLimits are each team's limit on the entry, by team name.
  teamLimits: TeamLimitView[];
};

// TeamLimitView is a team's limit on a global entry, and that team's tokens
// on it this month.
export type TeamLimitView = { teamId: number; team: string; limit: number; used: number };

// ModelsAdminView is the list of models. canSetDefault is false while the
// config file has an llm: block (adding, changing and removing still work).
// followingDefault counts the repositories that name no model, which a change
// of the default moves.
// windowOff is why Jobs get no context window or max output for now ("" when
// they do). compactionOff is why Jobs do not compact for now ("" when they
// can).
export type ModelsAdminView = {
  canSetDefault: boolean;
  followingDefault: number;
  windowOff: string;
  compactionOff: string;
  models: ModelAdminView[];
};

// --- model chains ---

// EntrySource says whose an entry is: a global entry (the admins') or a
// team's own.
export type EntrySource = "global" | "team";

// MarkClass is why the provider refused an entry: out of quota, out of
// credit, or its key was rejected.
export type MarkClass = "quota" | "billing" | "auth";

// MarkView is what the provider said about an entry: quota or billing until
// until, or auth (until null: until its key is edited). live is false once
// until has passed; reviews then use the entry again.
export type MarkView = { class: MarkClass; until: string | null; setAt: string; live: boolean };

// EntryState is what reviews do with a chain entry now. model_limit and
// team_limit: its model limit, or the owner team's limit on it, is used up
// this month.
export type EntryState =
  | "ready"
  | "exhausted"
  | "key_rejected"
  | "removed"
  | "not_allowed"
  | "not_owner"
  | "key_unusable"
  | "model_limit"
  | "team_limit";

// ChainEntryView is an entry of a chain, or one that may be put in it
// (position 0). class and until are its mark's ("" and null with none);
// canClear is whether the session may clear the mark. fixed is set on the
// config file's entries, which stay at the front of the global chain. Never
// a base URL or a key.
export type ChainEntryView = {
  position: number;
  source: EntrySource;
  id: string;
  name: string;
  provider: string;
  model: string;
  team: string;
  state: EntryState;
  class: MarkClass | "";
  until: string | null;
  canClear: boolean;
  fixed: boolean;
};

// ChainView is a chain as GET .../chain shows it. scope is the chain asked
// for; source is where its entries come from (a repository's own chain, its
// owner team's, named by team, or the global one). readOnly is set when the
// session may not change it; choices are then empty. savedByAdmin says an
// admin saved it: a repository chain an admin saved may hold global entries
// teams may not use. source "chain" is a scan list with none of its own, none
// from the team and none from the admin: it shows the review models in effect.
export type ChainView = {
  scope: "global" | "team" | "repo";
  source: "repository" | "team" | "global" | "chain";
  team: string;
  readOnly: boolean;
  savedByAdmin: boolean;
  entries: ChainEntryView[];
  choices: ChainEntryView[];
};

// MultiReviewView is a repository's multi review on its page. on is true
// with a reviewer beyond reviewer 1. reviewers counts them all, reviewer 1
// too (1 when off). judge is the name of the judge chain's first entry: ""
// with no judge, an empty judge chain or a removed entry.
export type MultiReviewView = { on: boolean; reviewers: number; judge: string };

// ReviewerChain is one of reviewers 2 to 5: its number and its chain.
export type ReviewerChain = { number: number; chain: ChainView };

// ReviewersView is GET .../reviewers: reviewers 2 to 5, reviewer 2 first,
// and the judge (reviewer 1 is GET .../chain). judge is null with no judge;
// its entries are empty when its last entry was deleted. warnings are what
// the card shows. addRefusal says why a reviewer can't be added now ("" when
// it can). Never a base URL or a key.
export type ReviewersView = {
  readOnly: boolean;
  reviewers: ReviewerChain[];
  judge: ChainView | null;
  warnings: string[];
  addRefusal: string;
};

// ReviewersUpdate is the body of PUT .../reviewers: reviewers 2 to 5 in
// order, each its entries, and the judge's entries. One save replaces them
// all; a reviewer left out is removed.
export type ReviewersUpdate = { reviewers: ChainRef[][]; judge: ChainRef[] };

// ChainRef names an entry in the body of a chain's PUT.
export type ChainRef = { source: EntrySource; id: string };

// ChainUpdate is the body of PUT .../chain: the entries in order.
export type ChainUpdate = { entries: ChainRef[] };

// APILimits are a client's caps on its requests (APILimitsView).
export type APILimits = {
  maxRequestBytes: number;
  maxFiles: number;
  maxInFlight: number;
  requestsPerHour: number;
  monthlyTokenBudget: number;
};

// APIKeyView is one of a client's keys: the prefix finds it in a leak scan,
// and the key itself is never shown again. expiresAt and lastUsedAt are null
// for a key that never expires and one never used.
export type APIKeyView = {
  id: number;
  name: string;
  prefix: string;
  createdAt: string;
  expiresAt: string | null;
  lastUsedAt: string | null;
};

// APIClientRow is one line of GET /api/admin/api-clients. The counts are of
// the reviews created from the 1st of the UTC month; tokens are all parts.
export type APIClientRow = {
  name: string;
  keys: number;
  reviewsThisMonth: number;
  failedThisMonth: number;
  tokensThisMonth: number;
};

// APIClientView is GET /api/admin/api-clients/{name}. modelId is "" for the
// default model. previousSecretUntil is there while the callback secret before
// the last rotation still signs. keys are newest first.
export type APIClientView = {
  name: string;
  skills: string[];
  modelId: string;
  callbackUrl: string;
  previousSecretUntil?: string;
  limits: APILimits;
  runBackend: RunBackend;
  // substrateAvailable is whether an admin turned Substrate on, as on a repository.
  substrateAvailable: boolean;
  keys: APIKeyView[];
  createdAt: string;
};

// APIClientInput is the body of POST /api/admin/api-clients; limits left out
// are the defaults.
export type APIClientInput = {
  name: string;
  skills: string[];
  modelId: string;
  callbackUrl: string;
  limits?: APILimits;
};

// APIClientEdit is the body of PUT /api/admin/api-clients/{name}: the name
// never changes, and limits are required.
// runBackend is always sent: the edit is a full replace, so a body without it
// would move the client to Jobs.
export type APIClientEdit = Omit<APIClientInput, "name"> & { limits: APILimits; runBackend: RunBackend };

// SubstrateView is GET and PUT /api/admin/substrate: the Substrate card as
// stored. An empty address or callbackUrl means the default beside it.
// problems is why the switch can't go on now. In the answer of a save with the
// switch off it holds the field problems only, so an empty list there does not
// mean that Substrate is ready: GET checks everything.
export type SubstrateView = {
  enabled: boolean;
  address: string;
  atespace: string;
  callbackUrl: string;
  workerLabels: Record<string, string>;
  defaultAddress: string;
  defaultCallbackUrl: string;
  jobsNamespace: string;
  problems: string[];
};

// SubstrateProblems is the body of the 400 of a Substrate save with problems.
export type SubstrateProblems = { error: string; problems: string[] };

// SubstrateSave is the body of PUT /api/admin/substrate: a full replace.
export type SubstrateSave = {
  enabled: boolean;
  atespace: string;
  address: string;
  callbackUrl: string;
  workerLabels: Record<string, string>;
};

// APIClientCreated is the 201 of a new client: the only time its callback
// secret is shown.
export type APIClientCreated = { client: APIClientView; callbackSecret: string };

// APIKeyCreated is the 201 of a new key: the only time the key is shown.
export type APIKeyCreated = { key: APIKeyView; secret: string };

// The values of the v1 review's enums: the same the API gives a caller.
export type APIStatus = "queued" | "running" | "completed" | "failed" | "superseded";
export type APIVerdict = "no_blocking_issues" | "has_blocking_issues" | "nothing_reviewed" | "failed";

// APIReviewRow is one line of GET /api/admin/api-clients/{name}/reviews.
// verdict is "" while the review has none.
export type APIReviewRow = {
  id: string;
  tenant: string;
  subject: string;
  title: string;
  status: APIStatus;
  verdict: APIVerdict | "";
  createdAt: string;
  finishedAt: string | null;
};

// APIReviewList is a page of a client's reviews, newest first. nextCursor is
// "" when there is no next page.
export type APIReviewList = { items: APIReviewRow[]; nextCursor: string };

// APIFinding is a finding of the v1 review (snake_case, as the API sends it).
// line, end_line, fix and suggestion are left out when empty; dismissed is
// there when an earlier dismissal on the subject covers the finding.
export type APIFinding = {
  id: string;
  fingerprint: string;
  file: string;
  line?: number;
  end_line?: number;
  severity: "blocking" | "suggestion";
  title: string;
  explanation: string;
  fix?: string;
  suggestion?: string;
  dismissed?: { reason: string; at: string };
};

// APIFiles is what a skill looked at: its verdict covers the reviewed files
// only. rule is the v1 rule that skipped a file; reason is why one that
// should have been reviewed was not.
export type APIFiles = {
  reviewed: string[];
  skipped: { path: string; rule: string }[];
  not_reviewed: { path: string; reason: string }[];
};

export type APISkill = { name: string; verdict: APIVerdict; findings: APIFinding[]; files: APIFiles };

// APIReviewBody is the v1 body of a review, as the API answers a caller.
// verdict, skills and usage are there once the review has a result; failure
// when it failed.
export type APIReviewBody = {
  id: string;
  subject: string;
  tenant: string;
  title: string;
  status: APIStatus;
  created_at: string;
  finished_at?: string;
  verdict?: APIVerdict;
  skills?: APISkill[];
  failure?: { step: string; reason: string };
  // cache_read, cache_write, reasoning and tokens are missing in a review that finished
  // before the release that counted all tokens: its body is kept as it was stored.
  usage?: { tokens_in: number; tokens_out: number; cache_read?: number; cache_write?: number; reasoning?: number; tokens?: number };
  test?: boolean;
};

// APICallback is a review's callback to its client: none, pending, delivered
// or gave_up, and every try so far, oldest first. statusCode is 0 for no
// answer; error is redacted and "" when the URL answered without a redirect.
export type APICallbackState = "none" | "pending" | "delivered" | "gave_up";
export type APICallbackAttempt = { at: string; statusCode: number; error: string; durationMs: number };
export type APICallback = { state: APICallbackState; attempts: APICallbackAttempt[] };

// APICallbackTest is the answer of POST /api/admin/api-clients/{name}/test-callback.
export type APICallbackTest = { statusCode: number; error: string; durationMs: number };

// APIReviewEvent is a dismissal or a restore made on a review; actor is
// "key <name>" or an admin's username, and reason is "" for a restore.
export type APIReviewEvent = {
  at: string;
  kind: "dismissed" | "undismissed";
  fingerprint: string;
  title: string;
  actor: string;
  reason: string;
};

// APIDismissal is a finding dismissed now for a review's subject, by this
// review or another.
export type APIDismissal = {
  fingerprint: string;
  severity: "blocking" | "suggestion";
  reason: string;
  actor: string;
  createdAt: string;
};

// APIDismissStatus is the answer of the dismiss routes.
export type APIDismissStatus = { status: "dismissed" | "already_dismissed" | "restored" | "not_dismissed" };

// APIReviewDetail is GET /api/admin/api-reviews/{id}. failure.detail is more
// than the caller is told, for admins, and may be "". model is null for a
// review that never started. history is the dismissals made on this review,
// dismissals what is dismissed for its subject now: the stored body does not
// change when a finding is dismissed.
export type APIReviewDetail = {
  id: string;
  client: string;
  tenant: string;
  subject: string;
  title: string;
  keyName: string;
  status: APIStatus;
  model: string | null;
  createdAt: string;
  finishedAt: string | null;
  failure: { step: string; reason: string; detail: string } | null;
  callback: APICallback;
  review: APIReviewBody;
  history: APIReviewEvent[];
  dismissals: APIDismissal[];
};

// InstanceAdminView is one instance in GET /api/admin/instances (admins).
// secrets has the fields the instance takes: review_token, approve_token
// (not when the review bot approves), webhook_secret (GitLab); review_app_key, approve_app_key or approve_token,
// webhook_secret (GitHub).
export type InstanceAdminView = {
  name: string;
  // trustedAuthorsOnly is the default of the instance's repositories.
  trustedAuthorsOnly: TrustMode;
  // teamsMayOnboard lets maintainers of any team switch on and claim
  // repositories of this instance.
  teamsMayOnboard: boolean;
  // monthlyTokenQuota is the instance's tokens per UTC month, null for none;
  // tokensThisMonth is what its repositories used so far.
  monthlyTokenQuota: number | null;
  tokensThisMonth: number;
  platform: Platform;
  source: "config" | "dashboard";
  removing: boolean;
  url: string;
  apiURL: string;
  // webhookURL is where the platform sends this instance's webhooks.
  webhookURL: string;
  reviewAppID: number;
  // approveAppID is the review App's own ID when the review App approves.
  approveAppID: number;
  approver: Approver;
  secrets: Record<string, SecretView>;
};

export type TeamRef = { id: number; name: string };

// --- the knowledge base ---

// KnowledgeScope is whose sources a request is about: the admins' global ones,
// or a team's.
export type KnowledgeScope = "global" | { team: number };

// KnowledgeSourcesView is GET /api/admin/knowledge and GET
// /api/teams/{id}/knowledge. canEdit is about sources; global is, on a team,
// the global sources assigned to it, and empty on the global list.
export type KnowledgeSourcesView = { canEdit: boolean; sources: KnowledgeSourceView[]; global: KnowledgeSourceView[] };

// KnowledgeSourceView is one source, an MCP server. The header value is never
// sent. Who does not manage it gets url and headerName as "" and no teams.
// headerBroken: the stored header value can't be opened. reconnect: v0.38.0
// saved it, and no model gets its tools until a Save that asks the server.
export type KnowledgeSourceView = {
  id: string;
  name: string;
  description: string;
  url: string;
  headerName: string;
  headerBroken: boolean;
  reconnect: boolean;
  serverName: string;
  serverVersion: string;
  tools: KnowledgeToolView[];
  teams: TeamRef[];
  health: KnowledgeHealthView;
};

// KnowledgeToolView is one tool that a source offers. description is the
// server's text. checked: a person says that the tool only reads.
export type KnowledgeToolView = { name: string; description: string; checked: boolean };

// KnowledgeHealthView is how the calls to a source went in the last 7 days. read
// counts the ones that worked, a search too.
export type KnowledgeHealthView = { read: number; failed: number; lastError: string };

// KnowledgeConnectView is what a server says about itself. The server wrote
// every text in it: show it as text only.
export type KnowledgeConnectView = { name: string; version: string; description: string; tools: KnowledgeConnectToolView[] };

// KnowledgeConnectToolView is one tool of a server. problem is why a source
// can't offer it, or "". 2 tools can have the same shown name, when both were
// cut.
export type KnowledgeConnectToolView = {
  name: string;
  description: string;
  readOnly: boolean;
  problem: string;
  inputs: KnowledgeInputView[];
};

// KnowledgeInputView is one input of a tool; type is its JSON Schema type.
export type KnowledgeInputView = { name: string; type: string; description: string; required: boolean };

// KnowledgeResult is what became of one call. off, over_limit and ignored are
// only in runs of v0.38.0.
export type KnowledgeResult = "read" | "searched" | "failed" | "dropped" | "off" | "over_limit" | "ignored";

// KnowledgeTestView is what a Test found. entry is the model entry it used, ""
// when no model was asked. note says why a review would get no doc, or "".
// tokens is null when no model was asked, and for a reader from whom note hides
// the exact error. tokensMissing: the provider reported no usage for a request,
// so the real number is higher.
export type KnowledgeTestView = {
  entry: string;
  ms: number;
  note: string;
  calls: RunKnowledgeCallView[];
  docs: KnowledgeTestDocView[];
  tokens: UsageTokensView | null;
  tokensMissing: boolean;
};

// KnowledgeTestDocView is one doc that a review would get. The model gave the
// name, and the text is the server's.
export type KnowledgeTestDocView = { name: string; source: string; tool: string; text: string };

// KnowledgeConnectInput is the body of a Connect. id is the stored source that
// the form edits: with it and no headerValue, the stored value is used, at the
// stored URL only.
export type KnowledgeConnectInput = { id?: string; url: string; headerName: string; headerValue: string };

// KnowledgeSourceInput is the body of a Save. teams is for a global source. A
// change that leaves tools out keeps the stored ones.
export type KnowledgeSourceInput = KnowledgeConnectInput & {
  name: string;
  description: string;
  tools?: KnowledgeToolInput[];
  teams: number[];
};

// KnowledgeToolInput is one tool that a source shall offer.
export type KnowledgeToolInput = { name: string; checked: boolean };

// KnowledgeTestInput is the body of a source's Test: the form, and what an MR
// description would say.
export type KnowledgeTestInput = KnowledgeSourceInput & { text: string };

// RepoKnowledgeView is GET /api/repositories/{instance}/{project}/knowledge:
// the sources of the owner team. note says why nothing can be read here, and
// imageNote that the Job image is too old for a review to read a doc. canEdit
// is whether the session may switch and test.
export type RepoKnowledgeView = {
  team: TeamRef | null;
  note: string;
  imageNote: string;
  canEdit: boolean;
  sources: RepoKnowledgeSourceView[];
};

// RepoKnowledgeSourceView is one source of a repository. global: an admin's.
// reconnect is as in KnowledgeSourceView.
export type RepoKnowledgeSourceView = {
  id: string;
  name: string;
  description: string;
  global: boolean;
  on: boolean;
  reconnect: boolean;
  tools: RepoKnowledgeToolView[];
};

// RepoKnowledgeToolView is one tool of a source. on is its own switch.
export type RepoKnowledgeToolView = { name: string; description: string; on: boolean };

// RepoKnowledgeInput is one switch of a repository and its new value. tool ""
// is the whole source.
export type RepoKnowledgeInput = { source: string; tool: string; on: boolean };
export type RepoKnowledgeTestInput = { text: string };

// RunKnowledgeView is what the lookup of a run did. note says why it read
// nothing, or that it read the docs of the review before again, or "". tokens
// and tokensMissing are as in a Test.
export type RunKnowledgeView = {
  note: string;
  calls: RunKnowledgeCallView[];
  tokens: UsageTokensView | null;
  tokensMissing: boolean;
};

// RunKnowledgeCallView is one call of a tool. arguments is a JSON object as
// text. A run of v0.38.0 has link in its place, and arguments is "". name is
// that of a doc that was handed over. reason is why the model chose the doc, or
// the error of a failed call, which may be a text of the source's server, or, in
// a run of v0.38.0, why a link was ignored.
export type RunKnowledgeCallView = {
  link: string;
  source: string;
  tool: string;
  arguments: string;
  name: string;
  result: KnowledgeResult;
  chars: number;
  reason: string;
};

// UserView is one account in GET /api/users: a local admin ("password") or
// an SSO account. invited is an SSO account an admin added that has not
// signed in yet.
export type UserView = {
  id: number;
  kind: "password" | "sso";
  username: string;
  email: string;
  role: "admin" | "user";
  invited: boolean;
  lastSignInAt: string | null;
  waiting: boolean;
  teams: TeamRef[];
};

// NewAccountView is a local admin just made, with its generated password:
// the only time it is shown.
export type NewAccountView = { username: string; password: string };

// TeamMemberView is a team's member: an SSO account and its role on the team.
export type MemberRole = "viewer" | "maintainer";
export type TeamMemberView = { accountId: number; username: string; email: string; role: MemberRole };

// TeamRepoView is a repository a team covers; project "" covers every
// repository of the instance.
// owner is the owner tick: the team whose models and chain the repository (or,
// for an instance entry, each repository of the instance with no owner of
// its own) uses. A team's save replaces the ticks too: a missing one is false.
export type TeamRepoView = { instance: string; project: string; owner: boolean };

// TeamView is one team. A team has no role of its own: each member has one.
export type TeamView = {
  id: number;
  name: string;
  members: TeamMemberView[];
  repos: TeamRepoView[];
};

// MyTeamView is a team of GET /api/me/teams: role is the session's on it
// ("admin" for an admin, who sees every team).
// The counts are the Teams list's: members; entries with a project;
// whole-instance entries; entries with the owner tick.
export type MyTeamView = {
  id: number;
  name: string;
  role: Role;
  repos: TeamRepoView[];
  memberCount: number;
  repoCount: number;
  instanceCount: number;
  ownedCount: number;
};

// TeamTab is a tab of the team page (?tab=).
export type TeamTab = "repositories" | "members" | "models" | "skills" | "knowledge" | "limits" | "usage";

// TeamEntryView is an entry of a team: a repository, or a whole instance
// (project ""). removed: it is no longer switched on, or its instance is gone
// or being removed; the next save drops it.
export type TeamEntryView = { instance: string; project: string; owner: boolean; paused: boolean; removed: boolean };

// TeamPageView is GET /api/teams/{id}. canEdit is an admin only (name and
// repositories). canManageMembers is an admin or a maintainer of the team
// (add, re-role and remove members). A member's email is "" unless the
// session has canManageMembers.
export type TeamPageView = {
  team: TeamRef;
  role: Role;
  canEdit: boolean;
  canManageMembers: boolean;
  members: TeamMemberView[];
  repos: TeamEntryView[];
  // skillUsers are the repositories the team owns whose skill list names one of
  // its skills (a team: entry), as "instance/path", sorted.
  skillUsers: string[];
};

// TeamSkillOption is one of the owner team's skills, as a repository's skill
// list may name it (TeamSkillOptionView): name has no team: prefix.
export type TeamSkillOption = { name: string; version: number; size: number };

// RepositoryChoiceView is one thing an admin may add to a team: a switched-on
// repository, or a whole instance (project ""). ownedBy is the other team
// that owns it at the same level, or null.
export type RepositoryChoiceView = { instance: string; project: string; paused: boolean; ownedBy: TeamRef | null };

// RepositoryChoicesView is GET /api/teams/{id}/repository-choices: one page.
// The whole-instance entries are on page 1 only.
export type RepositoryChoicesView = { items: RepositoryChoiceView[]; page: number; hasMore: boolean };

// TeamUsageRepoView is one repository in GET /api/teams/{id}/usage.
export type TeamUsageRepoView = { instance: string; project: string; tokens: UsageTokensView; reviews: number };

// TeamUsageView is GET /api/teams/{id}/usage (maintainers and admins).
// partialRange: the range starts before the oldest usage row with any owner
// team, so the numbers start there. tests is what the Tests of the team's
// knowledge sources used, a part of tokens that belongs to no repository.
export type TeamUsageView = {
  days: number;
  tokens: UsageTokensView;
  tests: UsageTokensView;
  reviews: number;
  daily: UsageDayView[];
  repositories: TeamUsageRepoView[];
  models: UsageNamedView[];
  partialRange: boolean;
};

// OwnerTeamView is a repository's owner team. open: the session may open the
// team's page. viaInstance: the team owns it through its entry for the whole
// instance.
export type OwnerTeamView = { id: number; name: string; open: boolean; viaInstance: boolean };

// TeamModelView is one of a team's own entries. baseURL is "" for a viewer;
// the key is only whether one is set. usedIn and mark are ModelAdminView's.
export type TeamModelView = {
  id: string;
  name: string;
  provider: string;
  model: string;
  baseURL: string;
  // contextWindow and maxOutput are ModelAdminView's (null: opencode's own).
  contextWindow: number | null;
  maxOutput: number | null;
  // compaction is ModelAdminView's.
  compaction: boolean;
  key: SecretView;
  // noKey is ModelAdminView's.
  noKey: boolean;
  usedIn: string[];
  mark: MarkView | null;
};

// ModelTestView is the answer of a model test: the HTTP status (0 when no
// answer came, with reason "cannot reach the host", "no answer in 30
// seconds" or, for a team maintainer, "not a public address"), the time in
// milliseconds, and for an admin at most 4 KiB of the body with the key
// redacted (the error text when status is 0). A team maintainer always gets
// body "".
export type ModelTestView = { ok: boolean; status: number; ms: number; body: string; reason: string };

// TeamModelsView is GET /api/teams/{id}/models. canEdit says the session may
// add, change and remove the entries (a maintainer of the team, or an admin).
// windowOff and compactionOff are ModelsAdminView's.
export type TeamModelsView = { team: TeamRef; role: Role; canEdit: boolean; windowOff: string; compactionOff: string; models: TeamModelView[] };

// TeamLimitsView is GET /api/teams/{id}/limits, for the team's maintainers
// and admins: the team's own entries with their limits (null: none), and the
// global entries an admin limited for the team. A global entry's model limit
// is only its state (modelLimit), because its numbers count other teams.
export type TeamLimitsView = { team: TeamRef; models: TeamModelLimitView[]; global: TeamGlobalLimitView[] };
export type TeamModelLimitView = { id: string; name: string; limit: number | null; used: number };
export type TeamGlobalLimitView = {
  id: string;
  name: string;
  limit: number;
  used: number;
  modelLimit: "none" | "room_left" | "used_up";
};

// AddUserBody is the body of POST /api/admin/users: an email, and the teams to
// put the account on, each with its role (viewer when left out).
export type AddUserBody = { email: string; teams?: { teamId: number; role?: MemberRole }[] };

// RepoTeamView is a team on a repository's settings page: direct is set when
// it lists the repository itself, wholeInstance when it covers every
// repository of the instance.
export type RepoTeamView = { id: number; name: string; members: number; direct: boolean; wholeInstance: boolean };

// RepoTeamsView is GET and PUT .../teams of a repository (admins).
export type RepoTeamsView = { teams: RepoTeamView[] };

// SignInMode is how people other than local admins sign in: "" (not set up),
// OIDC, or a JWT header a proxy adds.
export type SignInMode = "" | "oidc" | "jwt";

// JWTProviderView is one JWT provider of sign-in, in SignInAdminView and in
// the PUT body.
export type JWTProviderView = {
  label: string;
  header: string;
  issuer: string;
  audience: string;
  jwksURL: string;
  emailClaim: string;
};

// SignInAdminView is GET /api/admin/sign-in (and the answer of its PUT). The
// client secret is never sent, only whether one is set. source is "config"
// when the config file sets it: then editable is false. label and issuer are
// OIDC's; providers is the stored list in order, used only in jwt mode.
export type SignInAdminView = {
  source: "config" | "dashboard";
  editable: boolean;
  mode: SignInMode;
  label: string;
  issuer: string;
  clientID: string;
  clientSecret: SecretView;
  providers: JWTProviderView[];
  allowedDomains: string[];
  allowedEmails: string[];
  callbackURL: string;
};

// SignInBody is the body of PUT /api/admin/sign-in. A clientSecret left out
// keeps the stored one; "" removes it.
export type SignInBody = Omit<SignInAdminView, "source" | "editable" | "clientSecret" | "callbackURL"> & {
  clientSecret?: string;
};

// TeamMemberAdd is the body of POST /api/teams/{id}/members.
export type TeamMemberAdd = { email: string; role: MemberRole };

// TeamUpdate is the body of PUT /api/teams/{id}: it replaces everything.
export type TeamUpdate = {
  name: string;
  members: { accountId: number; role: MemberRole }[];
  repos: TeamRepoView[];
};

export type AuditView = {
  id: number;
  at: string;
  actor: string;
  action: string;
  instance: string;
  project: string;
  detail: string;
};

// AuditPageView is a page of the audit log; next is the before of the page
// after, 0 at the end. A short page with a next is not the last.
export type AuditPageView = { entries: AuditView[]; next: number };

// AuditActionsView is each action the audit log holds, once, sorted.
export type AuditActionsView = { actions: string[] };

// AvailableView is one page (50 at most) of the repositories the picker
// shows; hasMore says a later page may hold more. Each item has its state and
// its owner team's name ("" for none); instanceOwner is the team that owns
// the whole instance ("" for none). builtInRulesOff says why reviews would
// leave out the built-in rules chosen at Switch on ("" when they are used).
export type AvailableView = {
  items: { instance: string; project: string; platform: Platform; state: "off" | "paused" | "on"; ownerTeam: string; config: boolean }[];
  instanceOwner: string;
  page: number;
  hasMore: boolean;
  truncated: boolean;
  builtInRulesOff: string;
};

// SwitchOnBody is POST /api/repositories. ownerTeam makes that team the
// owner in the same step. skills, ruleSets and builtInRules are the review
// setup, checked as on the Settings tab and saved with the row; one left out
// keeps its value (null is the default list).
export type SwitchOnBody = {
  project: string;
  instance: string;
  ownerTeam?: number;
  skills?: string[] | null;
  ruleSets?: string[] | null;
  builtInRules?: string[] | null;
};

// ApiError is a non-2xx answer; message is the API's {"error"} text, for
// people, and code its {"code"}, for the client to test.
export class ApiError extends Error {
  readonly status: number;
  readonly code?: string;
  // body is the whole JSON error body, for the answers that carry more than
  // a message (the 409 of a skill delete).
  readonly body?: unknown;
  constructor(status: number, message: string, code?: string, body?: unknown) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.code = code;
    this.body = body;
  }
}

export const isStatus = (err: unknown, status: number) => err instanceof ApiError && err.status === status;

// isCSRFError is the 403 a write gets when its CSRF token is missing or
// stale (not the 403 of a user who isn't allowed).
export const isCSRFError = (err: unknown) => isStatus(err, 403) && (err as ApiError).code === "csrf";

// --- 401 ---

type Listener = () => void;
const unauthorized = new Set<Listener>();

// onUnauthorized calls fn whenever a call answers 401; it returns the
// function that stops it.
export function onUnauthorized(fn: Listener): () => void {
  unauthorized.add(fn);
  return () => {
    unauthorized.delete(fn);
  };
}

// onGateChange calls fn whenever a call answers the 403 of an account that
// is waiting for a team or must change its password: the account's state
// changed under the page, so /api/me must be read again. It returns the
// function that stops it.
export function onGateChange(fn: Listener): () => void {
  gateChanged.add(fn);
  return () => {
    gateChanged.delete(fn);
  };
}

const gateChanged = new Set<Listener>();
const gateCodes = new Set(["waiting", "password_change_required"]);

// A 401 from these is a wrong password, not an ended session: the caller
// shows it, and the browser doesn't go to sign-in. The exemption covers
// /auth/password/change when the session really ended too (its 401 is the
// same), which the page then can't tell from a wrong password; Sign out is
// on that page and recovers from it.
const wrongPasswordIs401 = new Set(["/auth/password", "/auth/password/change"]);

async function request<T>(
  method: string,
  path: string,
  body?: unknown,
  csrf?: string,
  quiet401 = false,
  signal?: AbortSignal,
): Promise<T> {
  const headers: Record<string, string> = { Accept: "application/json" };
  if (method !== "GET") {
    // Every write carries the session's CSRF token.
    headers["X-CSRF-Token"] = csrf ?? "";
  }
  if (body !== undefined) headers["Content-Type"] = "application/json";
  const res = await fetch(path, {
    method,
    headers,
    body: body === undefined ? undefined : JSON.stringify(body),
    credentials: "same-origin",
    signal,
  });
  if (res.status === 401 && !quiet401 && !wrongPasswordIs401.has(path)) {
    for (const fn of [...unauthorized]) fn();
  }
  if (!res.ok) {
    let message = `request failed (${res.status})`;
    let code: string | undefined;
    let body: unknown;
    try {
      const data: unknown = await res.json();
      body = data;
      if (data && typeof data === "object") {
        const { error, code: c } = data as { error?: unknown; code?: unknown };
        if (typeof error === "string") message = error;
        if (typeof c === "string") code = c;
      }
    } catch {
      // Not JSON: keep the generic message.
    }
    if (res.status === 403 && code !== undefined && gateCodes.has(code)) {
      for (const fn of [...gateChanged]) fn();
    }
    throw new ApiError(res.status, message, code, body);
  }
  if (res.status === 204) return undefined as T;
  return (await res.json()) as T;
}

export const api = {
  get: <T>(path: string) => request<T>("GET", path),
  // probe is get for a page that expects a 401 and shows it: the 401 does not
  // send the browser to the sign-in page.
  probe: <T>(path: string) => request<T>("GET", path, undefined, undefined, true),
  post: <T>(path: string, body: unknown, csrf: string) => request<T>("POST", path, body, csrf),
  put: <T>(path: string, body: unknown, csrf: string) => request<T>("PUT", path, body, csrf),
  del: <T>(path: string, csrf: string) => request<T>("DELETE", path, undefined, csrf),
  // signal stops the request, for a slow one that nobody waits for any more.
  write: <T>(method: WriteMethod, path: string, body: unknown, csrf: string, signal?: AbortSignal) =>
    request<T>(method, path, body, csrf, false, signal),
  // signIn signs a password account in: the sign-in form's CSRF token
  // first, then the password. The session is a cookie; nothing is returned.
  signIn: async (username: string, password: string): Promise<void> => {
    const { csrfToken } = await request<{ csrfToken: string }>("GET", "/auth/csrf");
    await request<void>("POST", "/auth/password", { username, password }, csrfToken);
  },
  // changePassword changes the signed-in password account's password; its
  // other sessions end.
  changePassword: (current: string, next: string, csrf: string) =>
    request<void>("POST", "/auth/password/change", { current, new: next }, csrf),
};

export type WriteMethod = "POST" | "PUT" | "DELETE";

// --- paths ---

const seg = encodeURIComponent;
// knowledgeBase is the path of a scope's sources.
const knowledgeBase = (scope: KnowledgeScope) =>
  scope === "global" ? "/api/admin/knowledge" : `/api/teams/${seg(String(scope.team))}/knowledge`;
// A project path keeps its slashes; each part is encoded on its own.
const proj = (project: string) => project.split("/").map(seg).join("/");

// periodPairs is a usage period as address parameters, always spelled out.
function periodPairs(p: UsagePeriod): [string, string | number][] {
  return "days" in p ? [["days", p.days]] : [["from", p.from], ["to", p.to]];
}

function periodQuery(p: UsagePeriod): string {
  return query(periodPairs(p));
}

// query builds "?a=1&b=2" from the set values, in order.
export function query(params: [string, string | number | undefined][]): string {
  const q = new URLSearchParams();
  for (const [k, v] of params) {
    if (v !== undefined && v !== "") q.append(k, String(v));
  }
  const s = q.toString();
  return s ? `?${s}` : "";
}

export const paths = {
  review: (instance: string, project: string, number: number) => `/reviews/${seg(instance)}/${proj(project)}/${seg(String(number))}`,
  repo: (instance: string, project: string) => `/repos/${seg(instance)}/${proj(project)}`,
  // The Security tab, opened on a finding (&finding=<id>) or a scan (&scan=<id>).
  repoSecurity: (instance: string, project: string, open: { finding?: number; scan?: string } = {}) =>
    `/repos/${seg(instance)}/${proj(project)}${query([["tab", "security"], ["finding", open.finding], ["scan", open.scan]])}`,

  // The Security scans page, and its list route.
  securityScans: "/security-scans",
  apiSecurityScans: (filter: SecurityScansFilter) =>
    `/api/security-scans${query([["state", filter.state], ["project", filter.project], ["days", filter.days], ["team", filter.team], ["cursor", filter.cursor]])}`,

  apiReview: (instance: string, project: string, number: number) =>
    `/api/reviews/${seg(instance)}/${proj(project)}/${seg(String(number))}`,
  // action is "rerun", "dismiss" or "restore".
  apiReviewAction: (instance: string, project: string, number: number, action: "rerun" | "dismiss" | "restore" | "start") =>
    `/api/reviews/${seg(instance)}/${proj(project)}/${seg(String(number))}/${action}`,
  apiRun: (id: string) => `/api/runs/${seg(id)}`,
  apiRunLog: (id: string) => `/api/runs/${seg(id)}/log`,
  apiRunDiagnostics: (id: string) => `/api/runs/${seg(id)}/diagnostics`,
  apiRunMemberLog: (id: string, member: string) => `/api/runs/${seg(id)}/members/${seg(member)}/log`,
  apiRunMemberDiagnostics: (id: string, member: string) => `/api/runs/${seg(id)}/members/${seg(member)}/diagnostics`,
  apiRepo: (instance: string, project: string) => `/api/repositories/${seg(instance)}/${proj(project)}`,
  // apiAdminRepo pauses (PUT {"enabled": false}) and resumes ({"enabled": true}) a repository.
  apiAdminRepo: (instance: string, project: string) => `/api/admin/repositories/${seg(instance)}/${proj(project)}`,
  // apiRepoClaim (POST {"team": id}) makes a team the owner of a repository
  // that is on or paused; apiRepoRelease (POST {}) takes the ownership off.
  apiRepoClaim: (instance: string, project: string) => `/api/repositories/${seg(instance)}/${proj(project)}/claim`,
  apiRepoRelease: (instance: string, project: string) => `/api/repositories/${seg(instance)}/${proj(project)}/release`,
  apiRepoInputs: (instance: string, project: string) => `/api/repositories/${seg(instance)}/${proj(project)}/inputs`,
  apiRepoGraph: (instance: string, project: string) => `/api/repositories/${seg(instance)}/${proj(project)}/graph`,
  apiRepoPastDismissals: (instance: string, project: string) =>
    `/api/repositories/${seg(instance)}/${proj(project)}/past-dismissals`,
  // days is 30 or 90.
  apiRepoSkillResults: (instance: string, project: string, days: 30 | 90) =>
    `/api/repositories/${seg(instance)}/${proj(project)}/skill-results${days === 30 ? "" : `?days=${days}`}`,
  // Admin pages and routes. The CSV is a plain GET download; instance and
  // project narrow it to one repository.
  // usage and usageRepo are the pages; keep carries the period and the token
  // kinds, each left out at its default.
  usage: (keep?: UsageKeep) => `/admin/usage${usageKeepQuery(keep)}`,
  usageRepo: (instance: string, project: string, keep?: UsageKeep) =>
    `/admin/usage/${seg(instance)}/${proj(project)}${usageKeepQuery(keep)}`,
  apiUsage: (period: UsagePeriod) => `/api/admin/usage${periodQuery(period)}`,
  apiRepoUsage: (instance: string, project: string, period: UsagePeriod) =>
    `/api/repositories/${seg(instance)}/${proj(project)}/usage${periodQuery(period)}`,
  apiUsageCSV: (period: UsagePeriod, instance?: string, project?: string) =>
    `/api/admin/usage.csv${query([...periodPairs(period), ["instance", instance], ["project", project]])}`,
  // days is 30 or 90.
  apiRepoSkillTokens: (instance: string, project: string, days: 30 | 90) =>
    `/api/repositories/${seg(instance)}/${proj(project)}/skill-results/tokens${days === 30 ? "" : `?days=${days}`}`,
  // Stop using: POST {fingerprint}.
  apiRepoPastDismissalStop: (instance: string, project: string) =>
    `/api/repositories/${seg(instance)}/${proj(project)}/past-dismissals/stop`,
  apiRepoTeams: (instance: string, project: string) => `/api/repositories/${seg(instance)}/${proj(project)}/teams`,
  // The repository's model chain: GET, PUT {entries}; POST .../reset to inherit again.
  apiRepoChain: (instance: string, project: string) => `/api/repositories/${seg(instance)}/${proj(project)}/chain`,
  // The knowledge base: a scope's sources, and a repository's switches.
  apiKnowledge: knowledgeBase,
  apiKnowledgeSource: (scope: KnowledgeScope, id: string) => `${knowledgeBase(scope)}/${seg(id)}`,
  apiKnowledgeConnect: (scope: KnowledgeScope) => `${knowledgeBase(scope)}/connect`,
  apiKnowledgeTest: (scope: KnowledgeScope) => `${knowledgeBase(scope)}/test`,
  apiRepoKnowledge: (instance: string, project: string) => `/api/repositories/${seg(instance)}/${proj(project)}/knowledge`,
  apiRepoKnowledgeTest: (instance: string, project: string) =>
    `/api/repositories/${seg(instance)}/${proj(project)}/knowledge/test`,
  apiRepoChainReset: (instance: string, project: string) => `/api/repositories/${seg(instance)}/${proj(project)}/chain/reset`,
  // The Security tab and its routes. A finding id is a number, a scan id a string.
  apiRepoSecurity: (instance: string, project: string) => `/api/repositories/${seg(instance)}/${proj(project)}/security`,
  apiRepoSecurityFindings: (instance: string, project: string, filter: SecurityFilter) =>
    `/api/repositories/${seg(instance)}/${proj(project)}/security/findings${query([["state", filter.state], ["severity", filter.severity], ["rule", filter.rule], ["category", filter.category], ["q", filter.q]])}`,
  apiRepoSecurityFinding: (instance: string, project: string, id: number) =>
    `/api/repositories/${seg(instance)}/${proj(project)}/security/findings/${seg(String(id))}`,
  apiRepoSecurityFindingAction: (instance: string, project: string, id: number, action: "dismiss" | "restore") =>
    `/api/repositories/${seg(instance)}/${proj(project)}/security/findings/${seg(String(id))}/${action}`,
  apiRepoSecurityScans: (instance: string, project: string) => `/api/repositories/${seg(instance)}/${proj(project)}/security/scans`,
  apiRepoSecurityScan: (instance: string, project: string, id: string) =>
    `/api/repositories/${seg(instance)}/${proj(project)}/security/scans/${seg(id)}`,
  apiRepoSecurityScanSarif: (instance: string, project: string, id: string) =>
    `/api/repositories/${seg(instance)}/${proj(project)}/security/scans/${seg(id)}/sarif`,
  apiRepoSecurityScanCancel: (instance: string, project: string, id: string) =>
    `/api/repositories/${seg(instance)}/${proj(project)}/security/scans/${seg(id)}/cancel`,
  apiRepoSecuritySettings: (instance: string, project: string) =>
    `/api/repositories/${seg(instance)}/${proj(project)}/security/settings`,
  apiRepoSecurityChain: (instance: string, project: string) => `/api/repositories/${seg(instance)}/${proj(project)}/security/chain`,
  apiRepoSecurityChainReset: (instance: string, project: string) =>
    `/api/repositories/${seg(instance)}/${proj(project)}/security/chain/reset`,
  // The repository's reviewers 2 to 5 and its judge: GET, PUT {reviewers, judge}.
  apiRepoReviewers: (instance: string, project: string) => `/api/repositories/${seg(instance)}/${proj(project)}/reviewers`,
  // The team pages of the user area, and the team routes.
  // team is a team's page; the tab is in ?tab=, and Repositories is the default.
  team: (id: number, tab?: TeamTab) =>
    `/teams/${seg(String(id))}${tab === undefined || tab === "repositories" ? "" : `?tab=${tab}`}`,
  apiTeam: (id: number) => `/api/teams/${seg(String(id))}`,
  apiTeamMembers: (id: number) => `/api/teams/${seg(String(id))}/members`,
  apiTeamMember: (id: number, accountId: number) => `/api/teams/${seg(String(id))}/members/${seg(String(accountId))}`,
  apiTeamUsage: (id: number, period: UsagePeriod) => `/api/teams/${seg(String(id))}/usage${periodQuery(period)}`,
  apiTeamRepositoryChoices: (id: number, search: string, page: number) =>
    `/api/teams/${seg(String(id))}/repository-choices?search=${encodeURIComponent(search)}&page=${page}`,
  apiTeamModels: (id: number) => `/api/teams/${seg(String(id))}/models`,
  apiTeamModel: (id: number, model: string) => `/api/teams/${seg(String(id))}/models/${seg(model)}`,
  apiTeamModelMark: (id: number, model: string) => `/api/teams/${seg(String(id))}/models/${seg(model)}/mark`,
  // Test a team entry: the form's values (POST {id?, provider?, model?, baseURL, apiKey?, noKey?}), or a saved one (no body).
  apiTeamModelsTest: (id: number) => `/api/teams/${seg(String(id))}/models/test`,
  apiTeamModelTest: (id: number, model: string) => `/api/teams/${seg(String(id))}/models/${seg(model)}/test`,
  apiTeamChain: (id: number) => `/api/teams/${seg(String(id))}/chain`,
  // A team's security scan models: GET, PUT {entries}; no entries clears them.
  apiTeamSecurityChain: (id: number) => `/api/teams/${seg(String(id))}/security/chain`,
  // A team's limits (GET), and the limit of one of its own entries: PUT {monthlyTokens}, DELETE for none.
  apiTeamLimits: (id: number) => `/api/teams/${seg(String(id))}/limits`,
  apiTeamModelLimit: (id: number, model: string) => `/api/teams/${seg(String(id))}/models/${seg(model)}/limit`,
  // The admin's security scan models: GET, PUT {entries}; no entries clears them.
  apiAdminSecurityChain: () => "/api/admin/security/chain",
  apiAdminModelMark: (id: string) => `/api/admin/models/${seg(id)}/mark`,
  // Test a global entry: the form's values (POST {id?, provider?, model?, baseURL, apiKey?, noKey?}), or a saved one (no body).
  apiModelsTest: "/api/admin/models/test",
  apiModelTest: (id: string) => `/api/admin/models/${seg(id)}/test`,
  // A global entry's model limit, and a team's limit on it: PUT {monthlyTokens}, DELETE for none.
  apiAdminModelLimit: (id: string) => `/api/admin/models/${seg(id)}/limit`,
  apiAdminModelTeamLimit: (id: string, team: number) => `/api/admin/models/${seg(id)}/team-limits/${seg(String(team))}`,
  apiRepoSettings: (instance: string, project: string) => `/api/repositories/${seg(instance)}/${proj(project)}/settings`,
  apiRepoReadiness: (instance: string, project: string) => `/api/repositories/${seg(instance)}/${proj(project)}/readiness`,
  apiRepoReadinessScan: (instance: string, project: string) =>
    `/api/repositories/${seg(instance)}/${proj(project)}/readiness/scan`,
  apiRepoReset: (instance: string, project: string) =>
    `/api/repositories/${seg(instance)}/${proj(project)}/settings/reset`,
  apiRepoCIJobNames: (instance: string, project: string) => `/api/repositories/${seg(instance)}/${proj(project)}/ci-job-names`,
  // The repositories the review App reaches, for the repository to link.
  apiLinkable: (instance: string, project: string, search: string) =>
    `/api/admin/linkable${query([
      ["instance", instance],
      ["repo", project],
      ["search", search],
    ])}`,
  // The client path is under /skills/view/ so a skill named like a page
  // (new, install, updates) still opens.
  skill: (name: string) => `/skills/view/${seg(name)}`,
  // A team's skill pages, under the team's page; the list is its Skills tab.
  teamSkill: (id: number, name: string) => `/teams/${seg(String(id))}/skills/view/${seg(name)}`,
  teamSkillNew: (id: number) => `/teams/${seg(String(id))}/skills/new`,
  teamSkillInstall: (id: number) => `/teams/${seg(String(id))}/skills/install`,
  teamSkillUpdates: (id: number, name: string) => `/teams/${seg(String(id))}/skills/updates${query([["skill", name]])}`,
  // The skill routes of a scope: the global library (admin writes) or one team.
  apiSkills: (scope: SkillScope) => (scope.team === undefined ? "/api/skills" : `/api/teams/${seg(String(scope.team))}/skills`),
  apiSkillOf: (scope: SkillScope, name: string) =>
    scope.team === undefined ? `/api/skills/${seg(name)}` : `/api/teams/${seg(String(scope.team))}/skills/${seg(name)}`,
  apiSkillVersionOf: (scope: SkillScope, name: string, version: number) =>
    `${scope.team === undefined ? "/api/skills" : `/api/teams/${seg(String(scope.team))}/skills`}/${seg(name)}/versions/${seg(String(version))}`,
  // Writes: POST with no name creates, PUT and DELETE take the name.
  apiSkillWrite: (scope: SkillScope, name?: string) =>
    `${scope.team === undefined ? "/api/admin/skills" : `/api/teams/${seg(String(scope.team))}/skills`}${name === undefined ? "" : `/${seg(name)}`}`,
  apiSkillCopyOf: (scope: SkillScope, name: string) =>
    `${scope.team === undefined ? "/api/admin/skills" : `/api/teams/${seg(String(scope.team))}/skills`}/${seg(name)}/copy`,
  apiTeamSkillFromLibrary: (id: number, name: string) => `/api/teams/${seg(String(id))}/library-skills/${seg(name)}/copy`,
  apiSkillFetchesOf: (scope: SkillScope) =>
    scope.team === undefined ? "/api/admin/skill-fetches" : `/api/teams/${seg(String(scope.team))}/skill-fetches`,
  apiSkillFetchOf: (scope: SkillScope, id: string) =>
    `${scope.team === undefined ? "/api/admin/skill-fetches" : `/api/teams/${seg(String(scope.team))}/skill-fetches`}/${seg(id)}`,
  apiSkillFetchActionOf: (scope: SkillScope, id: string, action: "install" | "update") =>
    `${scope.team === undefined ? "/api/admin/skill-fetches" : `/api/teams/${seg(String(scope.team))}/skill-fetches`}/${seg(id)}/${action}`,
  apiSkill: (name: string) => `/api/skills/${seg(name)}`,
  apiSkillVersion: (name: string, version: number) => `/api/skills/${seg(name)}/versions/${seg(String(version))}`,
  apiAdminSkill: (name: string) => `/api/admin/skills/${seg(name)}`,
  apiAdminSkillCopy: (name: string) => `/api/admin/skills/${seg(name)}/copy`,
  // The rule library: the client page is under /rules/view/ for the same
  // reason as a skill's.
  ruleSet: (name: string) => `/rules/view/${seg(name)}`,
  apiRuleSet: (name: string) => `/api/rule-sets/${seg(name)}`,
  apiAdminRuleSet: (name: string) => `/api/admin/rule-sets/${seg(name)}`,
  // The page that checks one installed skill's source for updates.
  skillUpdates: (name: string) => `/skills/updates${query([["skill", name]])}`,
  apiSkillFetches: "/api/admin/skill-fetches",
  // The API clients of the review API: the pages and the admin routes.
  clientPage: (name: string) => `/api-clients/${seg(name)}`,
  apiAdminClient: (name: string) => `/api/admin/api-clients/${seg(name)}`,
  apiAdminClientSecret: (name: string) => `/api/admin/api-clients/${seg(name)}/secret`,
  apiAdminClientTestCallback: (name: string) => `/api/admin/api-clients/${seg(name)}/test-callback`,
  apiAdminClientKeys: (name: string) => `/api/admin/api-clients/${seg(name)}/keys`,
  apiAdminClientKey: (name: string, id: number) => `/api/admin/api-clients/${seg(name)}/keys/${seg(String(id))}`,
  apiAdminClientReviews: (name: string) => `/api/admin/api-clients/${seg(name)}/reviews`,
  apiAdminReview: (id: string) => `/api/admin/api-reviews/${seg(id)}`,
  apiAdminReviewDismiss: (id: string, finding: string) =>
    `/api/admin/api-reviews/${seg(id)}/findings/${seg(finding)}/dismiss`,
  apiAdminReviewLog: (id: string) => `/api/admin/api-reviews/${seg(id)}/log`,
  apiAdminReviewDiagnostics: (id: string) => `/api/admin/api-reviews/${seg(id)}/diagnostics`,
  clientReviewPage: (name: string, id: string) => `/api-clients/${seg(name)}/reviews/${seg(id)}`,
  apiSkillFetch: (id: string) => `/api/admin/skill-fetches/${seg(id)}`,
  // action is "install" or "update".
  apiSkillFetchAction: (id: string, action: "install" | "update") => `/api/admin/skill-fetches/${seg(id)}/${action}`,
};

// safeHref is u when it is an absolute http or https address, else
// undefined: the only links the pages make to other sites.
export function safeHref(u: string | undefined): string | undefined {
  if (!u) return undefined;
  try {
    const parsed = new URL(u);
    if ((parsed.protocol === "https:" || parsed.protocol === "http:") && parsed.host !== "" && /^https?:\/\//i.test(u)) {
      return u;
    }
  } catch {
    // Not an absolute URL.
  }
  return undefined;
}
