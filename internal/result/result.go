// Package result reads the versioned JSON result that `pergent agent` delivers.
//
// Only the fields pergent.sh uses are declared; unknown fields are ignored, as
// the schema promises version 1 only grows. The schema is documented in the
// pergent repository, docs/agent-result-schema.md.
package result

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/gopaytech/pergent/render"
)

// SchemaVersion is the only result schema version this package reads.
const SchemaVersion = 1

// LeftOutNotePrefix starts the note pergent writes in a skill's notes when it
// left a finding out because of a past dismissal. pergent.sh reads the prefix:
// the text is pergent's, so changing it there means changing it here.
const LeftOutNotePrefix = "Left out because of past dismissals:"

// The notes pergent writes in a skill's notes about its context: how often it
// was full, and that a session could not be read. Both are matched whole. The
// texts are pergent's, from compactionNotes in internal/review/usage.go of
// pergent v0.18.0: check them there when pergent is upgraded.
var contextFullNote = regexp.MustCompile(`^The context was full (1 time|([2-9]|[1-9][0-9]+) times), so the model continued from a summary\.$`)

const contextUnreadNote = "pergent could not check if the context was compacted."

// CompactionNotes returns the notes of s about its context, in order; empty,
// never nil, for none.
func (s Skill) CompactionNotes() []string {
	out := []string{}
	for _, n := range s.Notes {
		if contextFullNote.MatchString(n) || n == contextUnreadNote {
			out = append(out, n)
		}
	}
	return out
}

// Result is one delivered review result.
type Result struct {
	SchemaVersion  int     `json:"schema_version"`
	Status         string  `json:"status"` // "completed" or "error"
	PergentVersion string  `json:"pergent_version"`
	Base           string  `json:"base"`
	Head           string  `json:"head"`
	Skills         []Skill `json:"skills"`
	Error          *Error  `json:"error"`
	Comment        Comment `json:"comment"`
	// ProviderError is the most severe classified provider error of the
	// skills' failures (a completed result only; nil from a pergent that
	// doesn't classify them). It is what a fallback is decided from.
	ProviderError *ProviderError `json:"provider_error,omitempty"`
	// Rules is set by a pergent that runs with path rules: whether its
	// built-ins were on and how many entries it used. nil from an older
	// image, whose review page says it does not use rules.
	Rules *RulesInfo `json:"rules,omitempty"`

	// MultiReview names the reviewers and the judge of a multi review's
	// judge result; absent from any other result.
	MultiReview *MultiReview `json:"multi_review,omitempty"`

	// Merged is set by Merge on a result that carries kept skills of an
	// earlier run: its comment covers only the skills that were re-run, so
	// the comment is always rendered again from the skills. MergeNote is set
	// by NoteUnmerged on a re-run whose earlier results could not be kept,
	// and is shown in the comment. Either marks the merge step as done.
	Merged    bool   `json:"merged,omitempty"`
	MergeNote string `json:"merge_note,omitempty"`

	// Incremental is set by MergeIncremental on the result of an incremental
	// review.
	Incremental *Incremental `json:"incremental,omitempty"`

	// OwnImpact is set by ForRun (never stored): a skill named impact in this
	// result is the repository's own skill, not the linked repositories' check.
	OwnImpact bool `json:"-"`
}

// Incremental says what an incremental review did: the files it reviewed
// again, the files it carried over from the review it builds on, and that
// review's head commit (the full SHA).
type Incremental struct {
	Reviewed int    `json:"reviewed"`
	Carried  int    `json:"carried"`
	From     string `json:"from"`
}

// Skill is the outcome of one skill. Findings stay raw: pergent.sh stores and
// forwards them (see Trim) and decodes them where it needs them (see Finding
// and ToRender). The other fields are what re-rendering the comment needs.
type Skill struct {
	Name     string            `json:"name"`
	Verdict  string            `json:"verdict"`
	Findings []json.RawMessage `json:"findings"`
	Files    Files             `json:"files"`

	Failures        []Failure     `json:"failures,omitempty"`
	Notes           []string      `json:"notes,omitempty"`
	Summaries       []Summary     `json:"summaries,omitempty"`
	Checks          []BatchChecks `json:"checks,omitempty"`
	Batches         int           `json:"batches,omitempty"`
	BatchesFinished int           `json:"batches_finished,omitempty"`

	// Confidence is the model's own score, 1 to 5 (0 when it gave none);
	// render applies the caps.
	Confidence       int    `json:"confidence,omitempty"`
	ConfidenceReason string `json:"confidence_reason,omitempty"`

	// MultiReview is how a multi review's judge merged the skill; absent
	// from any other result.
	MultiReview *SkillMultiReview `json:"multi_review,omitempty"`
}

// Finding is one finding of a skill, as the result stores it.
type Finding struct {
	ID           string `json:"id"`
	Fingerprint  string `json:"fingerprint"`
	File         string `json:"file"`
	Line         int    `json:"line,omitempty"`
	EndLine      int    `json:"end_line,omitempty"`
	Severity     string `json:"severity"`
	Title        string `json:"title"`
	Explanation  string `json:"explanation"`
	SuggestedFix string `json:"suggested_fix,omitempty"`
	Suggestion   string `json:"suggestion,omitempty"`

	// MultiReview is what a multi review's merge says about the finding.
	MultiReview *FindingMultiReview `json:"multi_review,omitempty"`

	// Linked is the caller, in a linked repository, that a finding of the
	// impact skill says the change breaks. It is nil on every other finding.
	// It is not drawn in the comment: the explanation names the caller.
	Linked *Linked `json:"linked,omitempty"`

	// Skill is the skill that reported the finding. It is not part of a
	// stored result: whoever reads the findings of a skill fills it in.
	Skill string `json:"-"`
}

// Linked is the place a finding of the impact skill points at in a linked
// repository: Repo is the link's name (owner/name), File and Line the caller.
// The text is the model's and the repository's: whoever draws it escapes it.
type Linked struct {
	Repo string `json:"repo"`
	File string `json:"file"`
	Line int    `json:"line"`
}

// Failure is a batch of a skill that did not finish, with the plain text of
// why.
type Failure struct {
	Files   []string `json:"files"`
	Message string   `json:"message"`
}

// Summary is the model's summary of one batch.
type Summary struct {
	Batch int    `json:"batch"`
	Text  string `json:"text"`
}

// BatchChecks is the checklist the model reported for one batch.
type BatchChecks struct {
	Batch    int     `json:"batch"`
	Dropped  int     `json:"dropped"`
	Findings int     `json:"findings"`
	Checks   []Check `json:"checks"`
}

// Check is one checklist item.
type Check struct {
	Section string `json:"section"`
	Name    string `json:"name"`
	Status  string `json:"status"`
	Detail  string `json:"detail"`
}

// notReviewed is the part of a files.not_reviewed entry pergent.sh reads.
type notReviewed struct {
	Path string `json:"path"`
}

// Files records what a skill looked at. Its verdict covers Reviewed only.
// Carried is the files an incremental review left out because the last review
// covers them.
type Files struct {
	Reviewed    []string          `json:"reviewed"`
	Carried     []string          `json:"carried,omitempty"`
	Skipped     []Skipped         `json:"skipped"`
	NotReviewed []json.RawMessage `json:"not_reviewed"`
	// Deleted lists the reviewed files the change deleted, and Renamed the
	// pure renames whose old path was checked. Both are written by pergent's
	// --check-deleted and are absent from an older result.
	Deleted []string  `json:"deleted,omitempty"`
	Renamed []Renamed `json:"renamed,omitempty"`
	// Rules is the path rule each reviewed file was checked with, for the
	// files that had one; absent from an older result.
	Rules []FileRule `json:"rules,omitempty"`
}

// FileRule is the rule a reviewed file was checked with: "repo:<glob>",
// "dashboard:<set>:<glob>" or "built-in:<name>".
type FileRule struct {
	Path string `json:"path"`
	Rule string `json:"rule"`
}

// RulesInfo is a result's top-level rules object.
type RulesInfo struct {
	BuiltIn bool `json:"built_in"`
	Entries int  `json:"entries"`
}

// RedactedMarker is the text pergent writes in place of a credential when it
// redacts a result (its internal/redact placeholder). Every path in Files is
// redacted, so two different paths can arrive as the same text.
const RedactedMarker = "[REDACTED]"

// Renamed is a reviewed file the change renamed: Path is its new path, which
// files.reviewed also lists, and From the old one.
type Renamed struct {
	Path string `json:"path"`
	From string `json:"from"`
}

// Skipped is a file left out of a review, and the rule that left it out.
type Skipped struct {
	Path string `json:"path"`
	Rule string `json:"rule"`
}

// Error is the reason an error result carries.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ProviderError is what pergent read from the provider's error: Class is
// quota, billing, auth or rate_limit, kept as the text it came as (a class a
// later pergent adds reads as no known one). Status is the HTTP status, 0
// when opencode gave none; Provider and Model are what the run was given.
type ProviderError struct {
	Class    string `json:"class"`
	Status   int    `json:"status,omitempty"`
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	// Role is "judge" on the error of a multi review's judge (or of its
	// one-reviewer check); empty for every other provider error.
	Role string `json:"role,omitempty"`
}

// MultiReview is what a multi review's judge result says about its run:
// each reviewer, by its --reviewer number, and the judge.
type MultiReview struct {
	Reviewers []MultiReviewer `json:"reviewers"`
	Judge     MultiJudge      `json:"judge"`
}

// MultiReviewer is one reviewer. Number starts at 1. Usable is false when
// the CLI could not use the reviewer's result at all; a usable reviewer can
// still have failed for one skill (SkillMultiReview.Failed).
type MultiReviewer struct {
	Number int  `json:"number"`
	Usable bool `json:"usable"`
}

// MultiJudge names the judge's model. Judged is false when no judge run was
// allowed (--no-judge); then Provider and Model are empty.
type MultiJudge struct {
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	Judged   bool   `json:"judged"`
}

// SkillMultiReview is how a multi review merged one skill: Reviewers are the
// reviewers whose answers were used, Failed the others. Judge is the judge
// run's status ("ok", "failed", "skipped" or "not_run", pergent's text kept
// as it came), and JudgeCause why it failed. ExactMerge is true when the
// merge is exact, not judged.
type SkillMultiReview struct {
	Reviewers  []int  `json:"reviewers"`
	Failed     []int  `json:"failed,omitempty"`
	Judge      string `json:"judge"`
	JudgeCause *Cause `json:"judge_cause,omitempty"`
	ExactMerge bool   `json:"exact_merge,omitempty"`
}

// Cause is why a judge run failed.
type Cause struct {
	Kind          string         `json:"kind"`
	Message       string         `json:"message"`
	ProviderError *ProviderError `json:"provider_error,omitempty"`
}

// FindingMultiReview is what a multi review's merge says about a finding:
// the reviewers (1-based numbers) that found it, the fingerprints of the
// same finding from other reviewers (a dismissal of any of them dismisses
// this one), and what the judge said. Reason is model text.
type FindingMultiReview struct {
	FoundBy           []int    `json:"found_by"`
	Also              []string `json:"also,omitempty"`
	JudgeDisagreed    bool     `json:"judge_disagreed,omitempty"`
	Reason            string   `json:"reason,omitempty"`
	RatedSuggestionBy []int    `json:"rated_suggestion_by,omitempty"`
	Unjudged          bool     `json:"unjudged,omitempty"`
}

// Tokens is the model usage of runs.
type Tokens struct {
	Input      int `json:"input"`
	Output     int `json:"output"`
	Reasoning  int `json:"reasoning"`
	CacheRead  int `json:"cache_read"`
	CacheWrite int `json:"cache_write"`
}

// Comment is the rendered comment, ready to post.
type Comment struct {
	Markdown      string `json:"markdown"`
	FindingsBlock string `json:"findings_block"`
}

// Parse decodes and validates a result. It rejects another schema version, a
// status other than "completed" or "error", an empty comment and a completed
// result without skills, so a malformed result is never mistaken for a pass.
func Parse(data []byte) (*Result, error) {
	var r Result
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("decode result: %w", err)
	}
	if r.SchemaVersion != SchemaVersion {
		return nil, fmt.Errorf("unsupported result schema_version %d (want %d)", r.SchemaVersion, SchemaVersion)
	}
	switch r.Status {
	case "completed":
		if len(r.Skills) == 0 {
			return nil, errors.New("completed result has no skills")
		}
	case "error":
	default:
		return nil, fmt.Errorf("unknown result status %q", r.Status)
	}
	if r.Comment.Markdown == "" {
		return nil, errors.New("result has no comment.markdown")
	}
	for _, s := range r.Skills {
		for _, raw := range s.Findings {
			var f Finding
			if err := json.Unmarshal(raw, &f); err != nil {
				return nil, fmt.Errorf("decode a finding of skill %q: %w", s.Name, err)
			}
		}
	}
	return &r, nil
}

// ToRender is the result's skills in the form the comment renderer takes,
// with the verdicts as the result gives them. A finding without an ID gets
// one assigned, unique among the result's findings. A finding that does not
// decode is left out (Parse rejects such a result).
func ToRender(r *Result) []render.Skill {
	findings := make([][]Finding, len(r.Skills))
	var fps []string
	for i, s := range r.Skills {
		for _, raw := range s.Findings {
			var f Finding
			if json.Unmarshal(raw, &f) != nil {
				continue
			}
			findings[i] = append(findings[i], f)
			fps = append(fps, f.Fingerprint)
		}
	}
	ids := render.AssignIDs(fps)

	out := make([]render.Skill, len(r.Skills))
	for i, s := range r.Skills {
		rs := render.Skill{
			Name: s.Name, Verdict: s.Verdict, Reviewed: s.Files.Reviewed,
			Notes: s.Notes, Batches: s.Batches, BatchesFinished: s.BatchesFinished,
			Confidence: s.Confidence, ConfidenceReason: s.ConfidenceReason,
			Findings: []render.Finding{},
		}
		rs.MultiReview = renderSkillMultiReview(s.MultiReview)
		for _, f := range findings[i] {
			id := f.ID
			if id == "" {
				id = ids[f.Fingerprint]
			}
			rs.Findings = append(rs.Findings, render.Finding{
				ID: id, Fingerprint: f.Fingerprint, File: f.File, Line: f.Line, EndLine: f.EndLine,
				Severity: render.Severity(f.Severity), Title: f.Title,
				Explanation: f.Explanation, SuggestedFix: f.SuggestedFix, Suggestion: f.Suggestion,
				MultiReview: renderFindingMultiReview(f.MultiReview),
			})
		}
		for _, f := range s.Failures {
			rs.Failures = append(rs.Failures, render.Failure{Files: f.Files, Message: f.Message})
		}
		for _, f := range s.Files.Skipped {
			rs.Skipped = append(rs.Skipped, render.Skipped{Path: f.Path, Rule: f.Rule})
		}
		rs.Deleted = s.Files.Deleted
		for _, f := range s.Files.Renamed {
			rs.Renamed = append(rs.Renamed, render.Rename{Path: f.Path, From: f.From})
		}
		for _, f := range s.Files.Rules {
			rs.FileRules = append(rs.FileRules, render.FileRule{Path: f.Path, Rule: f.Rule})
		}
		for _, sum := range s.Summaries {
			rs.Summaries = append(rs.Summaries, render.Summary{Batch: sum.Batch, Text: sum.Text})
		}
		for _, bc := range s.Checks {
			rb := render.BatchChecks{Batch: bc.Batch, Dropped: bc.Dropped, Findings: bc.Findings}
			for _, c := range bc.Checks {
				rb.Checks = append(rb.Checks, render.Check{Section: c.Section, Name: c.Name, Status: c.Status, Detail: c.Detail})
			}
			rs.Checks = append(rs.Checks, rb)
		}
		out[i] = rs
	}
	return out
}

// renderSkillMultiReview is the skill's multi review for render:
// exact_merge is render's Exact. The judge's status and cause stay here, for
// the run page.
func renderSkillMultiReview(m *SkillMultiReview) *render.SkillMultiReview {
	if m == nil {
		return nil
	}
	return &render.SkillMultiReview{Reviewers: m.Reviewers, Failed: m.Failed, Exact: m.ExactMerge}
}

// renderFindingMultiReview is the finding's multi review for render, field
// for field: Also reaches render, so a dismissal of a merged fingerprint
// dismisses the finding.
func renderFindingMultiReview(m *FindingMultiReview) *render.FindingMultiReview {
	if m == nil {
		return nil
	}
	return &render.FindingMultiReview{
		FoundBy: m.FoundBy, Also: m.Also, JudgeDisagreed: m.JudgeDisagreed, Reason: m.Reason,
		RatedSuggestionBy: m.RatedSuggestionBy, Unjudged: m.Unjudged,
	}
}

// ChangedFiles is the paths of every file any skill reviewed, skipped or
// could not review, sorted: the changed files of the change, as far as the
// result knows them.
func ChangedFiles(r *Result) []string {
	seen := map[string]bool{}
	for _, s := range r.Skills {
		for _, p := range s.Files.Reviewed {
			seen[p] = true
		}
		for _, f := range s.Files.Skipped {
			seen[f.Path] = true
		}
		for _, raw := range s.Files.NotReviewed {
			var n notReviewed
			if json.Unmarshal(raw, &n) == nil && n.Path != "" {
				seen[n.Path] = true
			}
		}
	}
	paths := make([]string, 0, len(seen))
	for p := range seen {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	return paths
}

type trimmed struct {
	SchemaVersion int            `json:"schema_version"`
	Status        string         `json:"status"`
	Skills        []trimmedSkill `json:"skills"`
}

type trimmedSkill struct {
	Name     string            `json:"name"`
	Findings []json.RawMessage `json:"findings"`
}

// Trim reduces a result to what a later run needs as --previous: the schema
// version, the status and each skill's name and findings, which are kept
// verbatim.
func Trim(data []byte) ([]byte, error) {
	var r Result
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("decode result: %w", err)
	}
	t := trimmed{SchemaVersion: r.SchemaVersion, Status: r.Status, Skills: make([]trimmedSkill, 0, len(r.Skills))}
	for _, s := range r.Skills {
		f := s.Findings
		if f == nil {
			f = []json.RawMessage{}
		}
		t.Skills = append(t.Skills, trimmedSkill{Name: s.Name, Findings: f})
	}
	return json.Marshal(t)
}

// FailedSkills names the skills a "review failed" re-run reviews again: those
// whose verdict is "failed" (or one pergent.sh does not know, as the policy
// treats it) and those that are "no_blocking_issues" yet list files they could
// not review. The verdicts are the ones the policy decides on, after
// dismissals ds are applied: a skill whose blocking findings are all
// dismissed is "no_blocking_issues", so it is failed when it also lists files
// it could not review. whole is true when no skill can be singled out: the
// result is an error or has no skills; the whole review is then re-run.
func FailedSkills(r *Result, ds []render.Dismissal) (names []string, whole bool) {
	if r.Status != "completed" || len(r.Skills) == 0 {
		return nil, true
	}
	decided := render.ApplyDismissals(ToRender(r), ds)
	for i, s := range r.Skills {
		switch decided[i].Verdict {
		case "has_blocking_issues":
		case "no_blocking_issues":
			if len(s.Files.NotReviewed) > 0 {
				names = append(names, s.Name)
			}
		default:
			names = append(names, s.Name)
		}
	}
	return names, false
}

// NoteBaseUnreadable is the note of a re-run whose earlier results of the
// other skills could not be kept.
const NoteBaseUnreadable = "earlier results of the other skills could not be read"

// Merge combines the result of a partial re-run with the result it builds on:
// the skills in subset come from partial, every other skill from base. The
// base's order is kept (a subset skill takes the place of its earlier result;
// one the base lacks goes last), a skill of subset that partial lacks is a
// failed skill (never dropped, which would pass it unreviewed), and each skill
// is kept as it was delivered, fields that Result does not declare included. Finding IDs are assigned again over all the findings
// of the merged result, so they stay unique. The envelope and the comment are
// partial's, except that the base's incremental counts are kept, and the
// result is marked Merged.
//
// It fails when partial is not a completed result, when base is not a usable
// completed result of the same base and head commits, or when subset is empty:
// the caller then keeps partial alone (see NoteUnmerged).
func Merge(partial, base []byte, subset []string) ([]byte, error) {
	if len(subset) == 0 {
		return nil, errors.New("no skills were re-run")
	}
	pr, err := Parse(partial)
	if err != nil {
		return nil, fmt.Errorf("the re-run result: %w", err)
	}
	br, err := Parse(base)
	if err != nil {
		return nil, fmt.Errorf("the earlier result: %w", err)
	}
	switch {
	case pr.Status != "completed":
		return nil, errors.New("the re-run result is not completed")
	case br.Status != "completed":
		return nil, errors.New("the earlier result is not completed")
	case pr.Base != br.Base || pr.Head != br.Head:
		return nil, errors.New("the earlier result is for another commit")
	}

	var top, baseTop map[string]json.RawMessage
	var partialSkills, baseSkills []json.RawMessage
	if err := unmarshalSkills(partial, &top, &partialSkills); err != nil {
		return nil, err
	}
	if err := unmarshalSkills(base, &baseTop, &baseSkills); err != nil {
		return nil, err
	}

	fresh := map[string]json.RawMessage{}
	var freshOrder []string
	for i, raw := range partialSkills {
		name := pr.Skills[i].Name
		if _, dup := fresh[name]; !dup && slices.Contains(subset, name) {
			fresh[name] = raw
			freshOrder = append(freshOrder, name)
		}
	}
	var skills []json.RawMessage
	used := map[string]bool{}
	for i, raw := range baseSkills {
		name := br.Skills[i].Name
		if !slices.Contains(subset, name) {
			skills = append(skills, raw)
			continue
		}
		if used[name] {
			continue
		}
		used[name] = true
		skills = append(skills, freshOrMissing(fresh, name))
	}
	for _, name := range freshOrder {
		if !used[name] {
			used[name] = true
			skills = append(skills, fresh[name])
		}
	}
	for _, name := range subset {
		if !used[name] {
			used[name] = true
			skills = append(skills, freshOrMissing(fresh, name))
		}
	}

	skills, err = assignIDs(skills)
	if err != nil {
		return nil, err
	}
	if top["skills"], err = json.Marshal(skills); err != nil {
		return nil, err
	}
	// What the base covered stays true of the merged result while a skill is
	// kept from it: a re-run of some skills is no full review. A re-run of
	// every skill carries nothing over.
	delete(top, "incremental")
	if v, ok := baseTop["incremental"]; ok && slices.ContainsFunc(br.Skills, func(s Skill) bool { return !slices.Contains(subset, s.Name) }) {
		top["incremental"] = v
	}
	top["merged"] = json.RawMessage("true")
	return json.Marshal(top)
}

// failedMessage is why a skill that was asked for is failed in a merge.
const failedMessage = "The re-run returned no result for this skill."

// freshOrMissing is the re-run's result for name, or a failed skill when the
// re-run has none.
func freshOrMissing(fresh map[string]json.RawMessage, name string) json.RawMessage {
	if raw, ok := fresh[name]; ok {
		return raw
	}
	missing, _ := json.Marshal(Skill{
		Name: name, Verdict: "failed", Findings: []json.RawMessage{},
		Files:    Files{Reviewed: []string{}, Skipped: []Skipped{}, NotReviewed: []json.RawMessage{}},
		Failures: []Failure{{Files: []string{}, Message: failedMessage}},
	})
	return missing
}

// unmarshalSkills decodes data into its top-level fields and the raw skills
// among them.
func unmarshalSkills(data []byte, top *map[string]json.RawMessage, skills *[]json.RawMessage) error {
	if err := json.Unmarshal(data, top); err != nil {
		return fmt.Errorf("decode result: %w", err)
	}
	if raw, ok := (*top)["skills"]; ok {
		if err := json.Unmarshal(raw, skills); err != nil {
			return fmt.Errorf("decode skills: %w", err)
		}
	}
	return nil
}

// assignIDs sets each finding's "id" in skills to the short ID of its
// fingerprint, unique among all the findings (render.AssignIDs). A finding
// without a fingerprint keeps what it has.
func assignIDs(skills []json.RawMessage) ([]json.RawMessage, error) {
	type found struct {
		skill   map[string]json.RawMessage
		finding []map[string]json.RawMessage
	}
	decoded := make([]found, len(skills))
	var fps []string
	for i, raw := range skills {
		if err := json.Unmarshal(raw, &decoded[i].skill); err != nil {
			return nil, fmt.Errorf("decode a skill: %w", err)
		}
		fr, ok := decoded[i].skill["findings"]
		if !ok {
			continue
		}
		if err := json.Unmarshal(fr, &decoded[i].finding); err != nil {
			return nil, fmt.Errorf("decode findings: %w", err)
		}
		for _, f := range decoded[i].finding {
			if fp := fingerprintOf(f); fp != "" {
				fps = append(fps, fp)
			}
		}
	}
	ids := render.AssignIDs(fps)

	out := make([]json.RawMessage, len(skills))
	for i, d := range decoded {
		if len(d.finding) == 0 {
			out[i] = skills[i]
			continue
		}
		for _, f := range d.finding {
			if fp := fingerprintOf(f); fp != "" {
				f["id"], _ = json.Marshal(ids[fp])
			}
		}
		var err error
		if d.skill["findings"], err = json.Marshal(d.finding); err != nil {
			return nil, err
		}
		if out[i], err = json.Marshal(d.skill); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func fingerprintOf(f map[string]json.RawMessage) string {
	var fp string
	_ = json.Unmarshal(f["fingerprint"], &fp)
	return fp
}

// NoteUnmerged is data (a partial re-run's result) with note to show in its
// comment, for a re-run whose earlier results could not be merged: the review
// then covers only the skills that were re-run.
func NoteUnmerged(data []byte, note string) ([]byte, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		return nil, fmt.Errorf("decode result: %w", err)
	}
	n, err := json.Marshal(note)
	if err != nil {
		return nil, err
	}
	top["merge_note"] = n
	return json.Marshal(top)
}

// MergeIncremental combines the result of an incremental review with the last
// review's result, base, whose head commit is from. The skills are the
// partial's, in its order; a skill the base lacks is kept as it is. For a
// skill the base has, the findings on its carried files come over unchanged,
// the verdict is decided again over all the findings, and the checks are the
// base's with the new run's replacing the ones it reported again. A skill that
// started no run but carries files keeps the base's confidence, summaries,
// notes, checks and batch counts; one with no files left takes the new run's.
// A skill that ran and carries files keeps up to five of the base's left-out
// notes after its new notes.
// Each skill is kept as it was delivered, fields that Result does not
// declare included. Finding IDs are assigned again over all the findings. The
// envelope and the comment are partial's, and the result is marked Merged.
//
// It fails when partial is not a completed result, when base is not a usable
// completed result of from, or when a skill carries a file the base did not
// review (or a skill the base lacks): the caller then runs a full review, as a
// partial result alone would pass the files it left out.
func MergeIncremental(partial, base []byte, from string, ownImpact bool) ([]byte, error) {
	pr, err := Parse(partial)
	if err != nil {
		return nil, fmt.Errorf("the incremental result: %w", err)
	}
	br, err := Parse(base)
	if err != nil {
		return nil, fmt.Errorf("the earlier result: %w", err)
	}
	switch {
	case pr.Status != "completed":
		return nil, errors.New("the incremental result is not completed")
	case br.Status != "completed":
		return nil, errors.New("the earlier result is not completed")
	case br.Head != from:
		return nil, errors.New("the earlier result is for another commit")
	}

	var top, baseTop map[string]json.RawMessage
	var partialSkills, baseSkills []json.RawMessage
	if err := unmarshalSkills(partial, &top, &partialSkills); err != nil {
		return nil, err
	}
	if err := unmarshalSkills(base, &baseTop, &baseSkills); err != nil {
		return nil, err
	}

	earlier := map[string]int{}
	for i, s := range br.Skills {
		if _, dup := earlier[s.Name]; !dup {
			earlier[s.Name] = i
		}
	}
	skills := make([]json.RawMessage, len(partialSkills))
	for i, raw := range partialSkills {
		j, ok := earlier[pr.Skills[i].Name]
		if !ok {
			// Nothing of this skill was reviewed before, so it cannot carry.
			if len(pr.Skills[i].Files.Carried) > 0 {
				return nil, fmt.Errorf("skill %q carries files the earlier result has no review of", pr.Skills[i].Name)
			}
			skills[i] = raw
			continue
		}
		if skills[i], err = mergeIncrementalSkill(raw, pr.Skills[i], baseSkills[j], br.Skills[j]); err != nil {
			return nil, err
		}
	}

	// The linked repositories' check is not a skill that can be carried, but
	// an open one must not be lost by a run that did not repeat it (dispatch
	// runs it again while it is open, so this is the guard behind that rule).
	// It is kept as the last review left it.
	if !pr.HoldsImpact() && !ownImpact {
		if j, ok := earlier[ImpactSkill]; ok && impactIsOpen(br.Skills[j]) {
			skills = append(skills, baseSkills[j])
		}
	}

	skills, err = assignIDs(skills)
	if err != nil {
		return nil, err
	}
	if top["skills"], err = json.Marshal(skills); err != nil {
		return nil, err
	}
	if top["incremental"], err = json.Marshal(incrementalCounts(pr.Skills, from)); err != nil {
		return nil, err
	}
	top["merged"] = json.RawMessage("true")
	return json.Marshal(top)
}

// mergeIncrementalSkill merges one skill of an incremental run, raw and
// decoded as fresh, with the same skill of the last review, raw and decoded as
// earlier.
func mergeIncrementalSkill(raw json.RawMessage, fresh Skill, rawEarlier json.RawMessage, earlier Skill) (json.RawMessage, error) {
	var m, em map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("decode a skill: %w", err)
	}
	if err := json.Unmarshal(rawEarlier, &em); err != nil {
		return nil, fmt.Errorf("decode a skill: %w", err)
	}

	// Only a file the last review really reviewed can be carried.
	carried := map[string]bool{}
	for _, p := range fresh.Files.Carried {
		if !slices.Contains(earlier.Files.Reviewed, p) {
			return nil, fmt.Errorf("skill %q carries %q, which the earlier result did not review", fresh.Name, p)
		}
		carried[p] = true
	}
	// A finding the new run reports again (same fingerprint) is the new one.
	seen := map[string]bool{}
	for _, f := range fresh.Findings {
		var d Finding
		if json.Unmarshal(f, &d) == nil && d.Fingerprint != "" {
			seen[d.Fingerprint] = true
		}
	}
	findings := append([]json.RawMessage{}, fresh.Findings...)
	for _, f := range earlier.Findings {
		var d Finding
		if json.Unmarshal(f, &d) == nil && carried[d.File] && !seen[d.Fingerprint] {
			findings = append(findings, f)
		}
	}
	var err error
	if m["findings"], err = json.Marshal(findings); err != nil {
		return nil, err
	}

	// A verdict other than the two clean ones (failed, or one pergent.sh
	// does not know) stays what the new run said.
	switch fresh.Verdict {
	case "has_blocking_issues", "no_blocking_issues":
		m["verdict"] = json.RawMessage(`"no_blocking_issues"`)
		if hasBlocking(findings) {
			m["verdict"] = json.RawMessage(`"has_blocking_issues"`)
		}
	}

	files := map[string]json.RawMessage{}
	if fr, ok := m["files"]; ok {
		if err := json.Unmarshal(fr, &files); err != nil {
			return nil, fmt.Errorf("decode files: %w", err)
		}
	}
	reviewed := append([]string{}, fresh.Files.Reviewed...)
	for _, p := range fresh.Files.Carried {
		if !slices.Contains(reviewed, p) {
			reviewed = append(reviewed, p)
		}
	}
	if files["reviewed"], err = json.Marshal(reviewed); err != nil {
		return nil, err
	}
	// A carried file is reviewed like any other, so a deletion or rename the
	// last review marked stays marked. A file the new run reviewed again is
	// not carried and takes the new run's word (a restored file is not deleted).
	deleted, renamed := carriedMarks(fresh, earlier)
	if len(deleted) > len(fresh.Files.Deleted) {
		if files["deleted"], err = json.Marshal(deleted); err != nil {
			return nil, err
		}
	}
	if len(renamed) > len(fresh.Files.Renamed) {
		if files["renamed"], err = json.Marshal(renamed); err != nil {
			return nil, err
		}
	}
	if rules := carriedRules(fresh, earlier); len(rules) > len(fresh.Files.Rules) {
		if files["rules"], err = json.Marshal(rules); err != nil {
			return nil, err
		}
	}
	if m["files"], err = json.Marshal(files); err != nil {
		return nil, err
	}

	if fresh.Batches > 0 || len(carried) == 0 {
		// A skill with no carried files reviewed all of its files (or has none
		// left), so the last review's checks, confidence and summaries say
		// nothing about them.
		base := earlier.Checks
		if len(carried) == 0 {
			base = nil
		}
		checks := mergeChecks(base, fresh.Checks)
		if len(carried) > 0 {
			// A blocker left out of a carried file is not reported again, so
			// the earlier note is the only trace of it.
			if notes, kept := keepLeftOutNotes(fresh.Notes, earlier.Notes); kept {
				if m["notes"], err = json.Marshal(notes); err != nil {
					return nil, err
				}
			}
		}
		delete(m, "checks")
		if len(checks) > 0 {
			if m["checks"], err = json.Marshal(checks); err != nil {
				return nil, err
			}
		}
		return json.Marshal(m)
	}
	// The skill started no run, so what the model said is the last review's.
	for _, key := range []string{"confidence", "confidence_reason", "summaries", "notes", "batches", "batches_finished", "checks"} {
		if v, ok := em[key]; ok {
			m[key] = v
		} else {
			delete(m, key)
		}
	}
	return json.Marshal(m)
}

// carriedRules is the files.rules of a merged skill: the new run's entries,
// then the last review's for the files the merge carries. A carry happens
// only when the rules did not change, so the old entries still hold.
func carriedRules(fresh, earlier Skill) []FileRule {
	rules := slices.Clone(fresh.Files.Rules)
	for _, p := range fresh.Files.Carried {
		if slices.Contains(fresh.Files.Reviewed, p) {
			continue
		}
		for _, fr := range earlier.Files.Rules {
			if fr.Path == p && !slices.ContainsFunc(rules, func(x FileRule) bool { return x.Path == p }) {
				rules = append(rules, fr)
			}
		}
	}
	return rules
}

// carriedMarks is the files.deleted and files.renamed of a merged skill: the
// new run's entries, then the last review's entries for the files the merge
// carries. Without carried marks they are the new run's own.
func carriedMarks(fresh, earlier Skill) ([]string, []Renamed) {
	deleted := slices.Clone(fresh.Files.Deleted)
	renamed := slices.Clone(fresh.Files.Renamed)
	for _, p := range fresh.Files.Carried {
		if slices.Contains(fresh.Files.Reviewed, p) {
			continue
		}
		if slices.Contains(earlier.Files.Deleted, p) && !slices.Contains(deleted, p) {
			deleted = append(deleted, p)
		}
		for _, r := range earlier.Files.Renamed {
			if r.Path == p && !slices.ContainsFunc(renamed, func(x Renamed) bool { return x.Path == p }) {
				renamed = append(renamed, r)
			}
		}
	}
	return deleted, renamed
}

// maxKeptLeftOutNotes is the most left-out notes of the last review that a
// merge keeps. pergent writes all of a review's entries as one note, so the
// next review's note usually contains the last one's and the list would gain a
// line per push.
const maxKeptLeftOutNotes = 5

// keepLeftOutNotes is the new run's notes followed by the left-out notes of
// the last review that they lack, and whether there was any to add. It keeps
// at most maxKeptLeftOutNotes of them, the newest, and none that a new or an
// already kept note covers (see leftOutCovers). A merge writes the new run's
// notes first and the notes it kept after them, so earlier is newest first: a
// note is kept unless a newer one covers it, and an older note never evicts a
// newer one.
func keepLeftOutNotes(fresh, earlier []string) ([]string, bool) {
	covered := slices.Clone(fresh)
	var kept []string
	for _, n := range earlier {
		if !strings.HasPrefix(n, LeftOutNotePrefix) || len(kept) >= maxKeptLeftOutNotes {
			continue
		}
		if slices.ContainsFunc(covered, func(c string) bool { return leftOutCovers(c, n) }) {
			continue
		}
		kept = append(kept, n)
		covered = append(covered, n)
	}
	return append(slices.Clone(fresh), kept...), len(kept) > 0
}

// leftOutMore is the end of a note that lists only some of its entries.
var leftOutMore = regexp.MustCompile(`(?:^|;| )\s*and \d+ more$`)

// leftOutEntries are the entries of a left-out note: its text after the
// prefix, without a trailing "and N more", split on "; ".
func leftOutEntries(note string) []string {
	text := strings.TrimSpace(strings.TrimPrefix(note, LeftOutNotePrefix))
	text = strings.TrimSpace(leftOutMore.ReplaceAllString(text, ""))
	if text == "" {
		return nil
	}
	return strings.Split(text, "; ")
}

// leftOutCovers reports whether note c says everything note n does: every
// entry of n is an entry of c. Whole entries are compared, not text, so a
// title that another entry merely contains is another finding. A note with no
// entries is covered only by itself.
func leftOutCovers(c, n string) bool {
	if c == n {
		return true
	}
	have := leftOutEntries(c)
	want := leftOutEntries(n)
	return len(want) > 0 && !slices.ContainsFunc(want, func(e string) bool { return !slices.Contains(have, e) })
}

// LeftOutCoveredBy reports whether the notes between them say everything note
// does: note is one of them, or each entry of note is an entry of one of them.
// It is leftOutCovers for a review's notes taken together.
func LeftOutCoveredBy(note string, notes []string) bool {
	if slices.Contains(notes, note) {
		return true
	}
	want := leftOutEntries(note)
	if len(want) == 0 {
		return false
	}
	var have []string
	for _, n := range notes {
		have = append(have, leftOutEntries(n)...)
	}
	return !slices.ContainsFunc(want, func(e string) bool { return !slices.Contains(have, e) })
}

// hasBlocking reports whether any of the raw findings is blocking.
func hasBlocking(findings []json.RawMessage) bool {
	for _, raw := range findings {
		var f Finding
		if json.Unmarshal(raw, &f) == nil && f.Severity == "blocking" {
			return true
		}
	}
	return false
}

// mergeChecks is the last review's checklist without the checks the new run
// reported again (same section and name), then the new run's batches,
// numbered 1..n. A batch of the last review that the replacing leaves empty
// is dropped.
func mergeChecks(earlier, fresh []BatchChecks) []BatchChecks {
	replaced := map[[2]string]bool{}
	for _, b := range fresh {
		for _, c := range b.Checks {
			replaced[[2]string{c.Section, c.Name}] = true
		}
	}
	var out []BatchChecks
	for _, b := range earlier {
		kept := make([]Check, 0, len(b.Checks))
		for _, c := range b.Checks {
			if !replaced[[2]string{c.Section, c.Name}] {
				kept = append(kept, c)
			}
		}
		if len(kept) == 0 && len(b.Checks) > 0 {
			continue
		}
		b.Checks = kept
		out = append(out, b)
	}
	out = append(out, fresh...)
	for i := range out {
		out[i].Batch = i + 1
	}
	return out
}

// incrementalCounts counts the distinct files the skills reviewed, and the
// distinct files they carried over that no skill reviewed.
func incrementalCounts(skills []Skill, from string) *Incremental {
	reviewed := map[string]bool{}
	for _, s := range skills {
		for _, p := range s.Files.Reviewed {
			reviewed[p] = true
		}
	}
	carried := map[string]bool{}
	for _, s := range skills {
		for _, p := range s.Files.Carried {
			if !reviewed[p] {
				carried[p] = true
			}
		}
	}
	return &Incremental{Reviewed: len(reviewed), Carried: len(carried), From: from}
}

// IncrementalNote is the line that says an incremental review left files to
// the last one, for the comment and the review page ("" for a full review).
func IncrementalNote(i *Incremental) string {
	if i == nil {
		return ""
	}
	files := "files"
	if i.Reviewed == 1 {
		files = "file"
	}
	from := i.From
	if len(from) > 7 {
		from = from[:7]
	}
	return fmt.Sprintf("Re-reviewed %d %s · %d carried over from `%s`", i.Reviewed, files, i.Carried, from)
}

// SupportsCarried reports whether the pergent that made the result reports
// files.carried and takes --carried: version 0.5.0 or later, with or without
// a leading "v". A version that is not exactly three numbers, major.minor.patch
// (a pre-release such as 0.5.0-rc1 included), is false.
func (r *Result) SupportsCarried() bool {
	supports, _ := CarriedSupport(r.PergentVersion)
	return supports
}

// CarriedSupport says whether pergent version takes --carried (0.5.0 or
// later, with or without a leading "v"), and whether the version is one it
// can tell: known is false unless it is exactly three numbers, major.minor.patch
// (a pre-release such as 0.5.0-rc1 is not).
func CarriedSupport(version string) (supports, known bool) {
	return VersionAtLeast(version, "0.5.0")
}

// VersionAtLeast says whether version is min or later, with or without a
// leading "v" on either, and whether both are versions it can tell: known is
// false unless each is exactly three numbers, major.minor.patch (a pre-release
// such as 0.5.0-rc1 is not).
func VersionAtLeast(version, min string) (atLeast, known bool) {
	v, ok := parseVersion(version)
	if !ok {
		return false, false
	}
	m, ok := parseVersion(min)
	if !ok {
		return false, false
	}
	for i := range v {
		if v[i] != m[i] {
			return v[i] > m[i], true
		}
	}
	return true, true
}

func parseVersion(version string) (n [3]int, ok bool) {
	parts := strings.Split(strings.TrimPrefix(version, "v"), ".")
	if len(parts) != 3 {
		return n, false
	}
	for i, p := range parts {
		if p == "" || strings.Trim(p, "0123456789") != "" {
			return n, false
		}
		var err error
		if n[i], err = strconv.Atoi(p); err != nil {
			return n, false
		}
	}
	return n, true
}
