package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gopaytech/pergent/render"

	"github.com/gopaytech/pergent.sh/internal/actions"
	"github.com/gopaytech/pergent.sh/internal/chain"
	"github.com/gopaytech/pergent.sh/internal/ci"
	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/forge"
	"github.com/gopaytech/pergent.sh/internal/kube"
	"github.com/gopaytech/pergent.sh/internal/policy"
	"github.com/gopaytech/pergent.sh/internal/result"
	"github.com/gopaytech/pergent.sh/internal/settings"
	"github.com/gopaytech/pergent.sh/internal/store"
)

const (
	// publishBatch is how many reported runs one publish pass takes.
	publishBatch = 20
	// publishBackoffBase is the first publish retry delay; it doubles each
	// attempt up to publishBackoffMax.
	publishBackoffBase = 10 * time.Second
	publishBackoffMax  = 10 * time.Minute

	reasonUnusableResult  = "pergent sent a result pergent.sh couldn't use: "
	supersededDescription = "Superseded by a newer push"
	// gaveUpDescription is the final status of a run whose review couldn't
	// be posted.
	gaveUpDescription = "pergent couldn't post its review"
)

// StatusState maps a policy status to the status set on the head. Anything
// but success and neutral, unknown statuses included, is failed: a status
// pergent.sh doesn't know is never success.
func StatusState(s policy.Status) forge.StatusState {
	switch s {
	case policy.StatusSuccess:
		return forge.StatusSuccess
	case policy.StatusNeutral:
		return forge.StatusNeutral
	default:
		return forge.StatusFailed
	}
}

// publishBackoff is the delay before the next publish of a run that has
// failed attempts times before: 10 s × 2^attempts, at most 10 minutes.
func publishBackoff(attempts int) time.Duration {
	if attempts < 0 {
		attempts = 0
	}
	if attempts > 6 { // 10 s << 6 is already past the cap
		return publishBackoffMax
	}
	return min(publishBackoffBase<<attempts, publishBackoffMax)
}

// PublishOnce posts up to 20 due reported runs: for each, the pergent comment
// (updated in place), the commit status on the run's head and, only for a
// clean review of the merge request's current head, the approve bot's
// approval, for which its CI jobs are read once more (confirmCI). An API review
// posts nothing: publishAPI stores its v1 result. A GitLab or store error puts
// the run back with backoff (the store gives up after the 10th attempt). A run
// that waits only because other reviews of its instance used the time for the CI
// reads (errNoCITime) is put off for publishBackoffBase and loses no attempt. One
// run's trouble never stops the others; the returned error is a failure to list
// the runs.
func (e *Engine) PublishOnce(ctx context.Context) error {
	// A multi review's reviewers first: a review whose reviewers all failed
	// is published below in this pass.
	if err := e.settleMembers(ctx); err != nil {
		e.log().Warn("couldn't settle the multi reviews' reviewers; trying again on the next pass", "error", e.redact(err.Error()))
	}
	runs, err := e.Store.RunsToPublish(ctx, e.now(), publishBatch)
	if err != nil {
		return fmt.Errorf("publish: list reported runs: %w", err)
	}
	// The CI reads of this pass have all their time (confirmCI).
	e.ciSpent = nil
	for _, run := range runs {
		log := e.log().With("run", run.ID, "instance", run.MR.Instance, "project", run.ProjectPath,
			"mr", run.MR.IID, "head", run.HeadSHA)
		if run.Kind == store.KindAPI {
			log = e.log().With("run", run.ID, "kind", store.KindAPI, "head", run.HeadSHA)
		}
		// Before anything is posted: a dropped attempt posts nothing but the
		// shared status.
		handled, err := e.fallBack(ctx, run, log)
		switch {
		case err != nil || handled:
		case run.Kind == store.KindAPI:
			err = e.publishAPI(ctx, run, log)
		default:
			err = e.publish(ctx, run, log)
		}
		if err == nil {
			continue
		}
		text := e.redact(err.Error())
		if ctx.Err() != nil {
			// Shutting down: the error is ours, not GitLab's. The run stays
			// reported and due, and no attempt is counted.
			log.Info("publish interrupted; the run will be published later", "error", text)
			return nil
		}
		if errors.Is(err, errNoCITime) {
			e.postponePublish(ctx, run, text, log)
			continue
		}
		e.retryPublish(ctx, run, text, log)
	}
	return nil
}

// publish posts one run. Any error means the run was not published.
func (e *Engine) publish(ctx context.Context, run store.Run, log *slog.Logger) error {
	plat, ok := e.Platforms.Get(run.MR.Instance)
	if !ok || plat.Forge == nil {
		return fmt.Errorf("no bots for instance %q", run.MR.Instance)
	}
	// Settings that can't be read publish nothing (the publish is retried),
	// and a repository that is gone gets failed: only a read neutral softens.
	failure, blocking := config.FailureStatusFailed, config.BlockingStatusFailed
	repo, ok, err := e.settings().Get(ctx, run.MR.Instance, run.ProjectPath)
	if err != nil {
		return fmt.Errorf("load repository settings: %w", err)
	}
	if ok {
		failure, blocking = repo.FailureStatus, repo.BlockingStatus
	}
	run, restarted, err := e.mergeBase(ctx, run, log)
	if err != nil {
		return err
	}
	if restarted {
		// A full review replaces this run: nothing of it is posted.
		return nil
	}
	// A repository switched off since the run was queued can only be
	// switched on again in the dashboard.
	advice := result.AdviceDashboard
	if ok && repo.Source == settings.SourceConfig {
		advice = result.AdviceConfig
	}
	if run, err = e.replaceStepAdvice(ctx, run, advice); err != nil {
		return err
	}
	// After the merges, so a check kept from an earlier run is held to the rule
	// too, and on every publish, so a republish checks it again.
	if run, err = e.holdImpact(ctx, run, log); err != nil {
		return err
	}
	rc, err := e.reviewComment(ctx, run)
	if err != nil {
		return err
	}
	o := rc.checked(e.outcome(run, chosenCI(run, repo, ok), log), log)
	// A repository switched off since the run was queued approves nothing
	// more: its review is posted as with approval turned off.
	o.ApprovalOff = !ok || !repo.Approve
	if o.Dismissals, err = e.dismissals(ctx, run.MR); err != nil {
		return err
	}
	// Before the threads: a multi review's threads hide its models too.
	o.MultiReview, o.MultiReviewOffNote, o.Hide = rc.names, rc.off, e.hideModel(run, rc.models...)
	// Findings on the diff are posted as threads before the comment is
	// decided: the comment lists the others.
	view := e.syncInline(ctx, plat, run, repo, ok, o, log)
	o.InlineOn, o.Inline, o.FindingNotes = view.On, view.Inline, view.Notes
	o.MaxComment, o.Redact = kube.CommentLimitGitLab, e.redact
	if plat.isGitHub() {
		o.MaxComment = kube.CommentLimitGitHub
	}
	o.Mention, o.FileURL = plat.Forge.Mention(), fileURL(plat.isGitHub(), run.WebURL, run.HeadSHA)
	if note, err := e.Store.CommentFooterNote(ctx); err != nil {
		// Only the footer's wording is lost: the comment says the built-in text.
		log.Warn("couldn't read the comment's footer text", "error", err.Error())
	} else {
		o.FooterNote = note
	}
	if run.ChainPosition > 1 && run.ModelEntryName != "" {
		// A backup entry reviewed it: the comment says which, and why.
		o.FallbackNote = policy.FallbackLine(run.ModelEntryName, run.FallbackClass)
	}
	o.KnowledgeNote = e.knowledgeLine(ctx, run, o, log)
	if policy.Decide(o, failure, blocking).Approve {
		// Only a review that would be approved depends on whether the
		// change is a draft and the approve side can reach the repository.
		var err error
		if o, err = e.approveInputs(ctx, plat, run, o); err != nil {
			return err
		}
	}
	if policy.Decide(o, failure, blocking).Approve {
		// Last, and before the comment, which shows the results.
		var err error
		if run, err = e.confirmCI(ctx, e.Store, plat, run, chosenCI(run, repo, ok)); err != nil {
			return err
		}
		o.CI = run.CIJobs
	}
	d := policy.Decide(o, failure, blocking)

	if err := e.upsertComment(ctx, plat.Forge, run, d.Comment); err != nil {
		return fmt.Errorf("post comment: %w", err)
	}
	if err := e.setStatus(ctx, plat, run, StatusState(d.Status), d.Description); err != nil {
		return fmt.Errorf("set commit status: %w", err)
	}
	approved, held := false, approvalMade
	if d.Approve {
		var err error
		if approved, held, err = e.approve(ctx, plat, run, log); err != nil {
			return err
		}
	}
	// Not approved now: an approval of this head from before is withdrawn,
	// also when the change turned into a draft while the approval was made.
	if !approved && (!d.Approve || held == heldDraft) {
		if err := e.withdrawRedecided(ctx, plat, run, log); err != nil {
			return err
		}
	}
	if err := e.Store.MarkPublished(ctx, run.ID, decisionOf(o, d, approved, held)); err != nil {
		return fmt.Errorf("mark published: %w", err)
	}
	log.Info("review published", "status", d.Status, "approved", approved)
	return nil
}

// mergeBase completes the result of a run that reviewed only part of the
// change, with the earlier run's: mergeIncremental for a push that reviewed
// only what changed, mergeSubset for a re-run of some skills.
//
// The returned run carries the stored result. restarted is true when the run
// was replaced by a full review and must not be published. An error is a
// failure of the store: the publish is retried.
func (e *Engine) mergeBase(ctx context.Context, run store.Run, log *slog.Logger) (store.Run, bool, error) {
	if run.Incremental {
		return e.mergeIncremental(ctx, run, log)
	}
	run, err := e.mergeSubset(ctx, run, log)
	return run, false, err
}

// mergeSubset completes the result of a re-run of some skills (a run with a
// base run): the skills it did not review are taken from the base run's result
// (result.Merge) and the whole is stored on the run, so the dashboard and the
// next run's previous result show the whole review. It is done once; a run
// whose result is already merged is returned as it is. A base result that
// can't be read or is for another commit (dispatch checks this too, and then
// reviews everything), or is missing altogether (a subset run with no base
// run), leaves the re-run as a review of its own skills only, with a note in
// the comment, and the policy never approves it.
//
// The returned run carries the stored result. An error is a failure of the
// store: the publish is retried.
func (e *Engine) mergeSubset(ctx context.Context, run store.Run, log *slog.Logger) (store.Run, error) {
	if len(run.SkillSubset) == 0 || run.FailureReason != "" || run.Result == nil {
		return run, nil
	}
	r, err := result.Parse(run.Result)
	if err != nil || r.Status != "completed" || r.Merged || r.MergeNote != "" {
		// Unusable results are decided as failures by outcome; the rest is
		// merged already or has nothing to merge.
		return run, nil
	}
	var merged []byte
	baseID := ""
	if run.BaseRunID == nil {
		err = errors.New("the run has no earlier run to merge with")
	} else {
		baseID = *run.BaseRunID
		base, found, lerr := e.Store.Run(ctx, baseID)
		if lerr != nil {
			return run, fmt.Errorf("load the run to merge with: %w", lerr)
		}
		if found && base.Result != nil {
			merged, err = result.Merge(run.Result, base.Result, run.SkillSubset)
		} else {
			err = errors.New("the earlier run or its result is gone")
		}
	}
	if err != nil {
		log.Warn("not merging with the earlier results of the other skills", "base_run", baseID, "error", e.redact(err.Error()))
		if merged, err = result.NoteUnmerged(run.Result, result.NoteBaseUnreadable); err != nil {
			// Never publish the subset without its note: retry the publish.
			return run, fmt.Errorf("note the unmerged result: %w", err)
		}
	}
	if err := e.Store.StoreMergedResult(ctx, run.ID, merged); err != nil {
		return run, fmt.Errorf("store the merged result: %w", err)
	}
	run.Result = merged
	return run, nil
}

// mergeIncremental completes the result of an incremental run (a push that
// reviewed only what changed since the base run): the files it carried over
// and their findings are taken from the base run's result
// (result.MergeIncremental) and the whole is stored on the run, so the comment,
// the dashboard and the next run's previous result show the whole review. It
// is done once; a result that is merged already, is not completed (an error
// result is published as it is), or is missing (the run failed) is returned as
// it is.
//
// A partial result alone would pass the files it left out, so a merge that
// can't be made (the base run or its result is gone, is for another commit, or
// lacks a carried file) replaces the run with a full review of the head
// (EnqueueRerun) and nothing is posted: restarted is true. An error is a
// failure of the store: the publish is retried.
func (e *Engine) mergeIncremental(ctx context.Context, run store.Run, log *slog.Logger) (store.Run, bool, error) {
	if run.FailureReason != "" || run.Result == nil {
		return run, false, nil
	}
	r, err := result.Parse(run.Result)
	if err != nil || r.Status != "completed" || r.Merged {
		return run, false, nil
	}
	var merged []byte
	baseID := ""
	if run.BaseRunID == nil {
		err = errors.New("the run has no earlier run to merge with")
	} else {
		baseID = *run.BaseRunID
		base, found, lerr := e.Store.Run(ctx, baseID)
		if lerr != nil {
			return run, false, fmt.Errorf("load the run to merge with: %w", lerr)
		}
		if found && base.Result != nil {
			merged, err = result.MergeIncremental(run.Result, base.Result, base.HeadSHA, !impactIsCheck(run))
		} else {
			err = errors.New("the earlier run or its result is gone")
		}
	}
	if err == nil {
		if err := e.Store.StoreMergedResult(ctx, run.ID, merged); err != nil {
			return run, false, fmt.Errorf("store the merged result: %w", err)
		}
		run.Result = merged
		return run, false, nil
	}

	log.Warn("not publishing the incremental review; reviewing everything instead", "base_run", baseID, "error", e.redact(err.Error()))
	// The run comes from a listing that may be old: a push since has
	// superseded it, and EnqueueRerun for this head would supersede the
	// push's run.
	cur, found, err := e.Store.Run(ctx, run.ID)
	if err != nil {
		return run, false, fmt.Errorf("reload the run: %w", err)
	}
	if !found || cur.State != store.Reported {
		log.Info("not queuing a full review: the run is no longer waiting to be published", "state", cur.State)
		return run, true, nil
	}
	id, created, err := e.Store.EnqueueRerun(ctx, run.MR, run.ProjectPath, run.HeadSHA, run.TargetBranch, store.TriggerRerun, nil, nil, true, false)
	if err != nil {
		return run, false, fmt.Errorf("queue a full review: %w", err)
	}
	if !created {
		// Something else covers the head already; this run is not published
		// either way.
		log.Info("not queuing a full review: the head has a run already", "covering_run", id)
	}
	e.Wake()
	return run, true, nil
}

// replaceStepAdvice stores the run's result with pergent's step-limit advice
// ("raise --max-turns") replaced by advice, which names where the limit is set
// for this repository, and returns the run carrying it. It runs after
// mergeBase, so a result kept from an earlier run is fixed too, and again on
// a retried publish, which finds nothing more to replace. A result that is not
// usable, or holds no such advice, is left as it is. An error is a failure of
// the store: the publish is retried.
func (e *Engine) replaceStepAdvice(ctx context.Context, run store.Run, advice string) (store.Run, error) {
	if run.FailureReason != "" || run.Result == nil {
		return run, nil
	}
	out, changed := result.ReplaceStepAdvice(run.Result, advice)
	if !changed {
		return run, nil
	}
	if err := e.Store.StoreMergedResult(ctx, run.ID, out); err != nil {
		return run, fmt.Errorf("store the result with its step-limit advice: %w", err)
	}
	run.Result = out
	return run, nil
}

// hideModel is how the comment's failure text is cleaned of the model and
// provider the run used (policy.HideModel): the comment never names them, and
// a provider's error can. It changes the text given to the comment only; the
// stored result keeps the full text for the dashboard. The base URLs are those
// of the entries that have the run's provider and model; a run that recorded
// neither is left alone, and so is one whose entry is gone and which has no
// URL to hide.
//
// others is the other models of a multi review's judge run (every
// reviewer's attempts and the judge): their providers, models and base URLs
// are hidden too (policy.HideModels), so no Job's entry reaches the comment.
// Without them it is the run's own model alone, as before.
func (e *Engine) hideModel(run store.Run, others ...store.ModelUsed) func(string) string {
	var provider, model string
	if run.Provider != nil {
		provider = *run.Provider
	}
	if run.Model != nil {
		model = *run.Model
	}
	if len(others) > 0 {
		return e.hideModels(append([]store.ModelUsed{{Provider: provider, Model: model}}, others...))
	}
	if provider == "" && model == "" {
		return nil
	}
	var urls []string
	for _, m := range e.registry().AllModels() {
		if m.LLM.Provider == provider && m.LLM.Model == model && m.LLM.BaseURL != "" {
			urls = append(urls, m.LLM.BaseURL)
		}
	}
	return func(text string) string { return policy.HideModel(text, provider, model, urls...) }
}

// hideModels is hideModel for every model of a multi review. A model with
// no provider and no name hides nothing; with none left, nil.
func (e *Engine) hideModels(models []store.ModelUsed) func(string) string {
	var refs []policy.ModelRef
	for _, m := range models {
		if (m.Provider != "" || m.Model != "") && !slices.Contains(refs, policy.ModelRef{Provider: m.Provider, Model: m.Model}) {
			refs = append(refs, policy.ModelRef{Provider: m.Provider, Model: m.Model})
		}
	}
	if len(refs) == 0 {
		return nil
	}
	var urls []string
	for _, m := range e.registry().AllModels() {
		for _, r := range refs {
			if m.LLM.Provider == r.Provider && m.LLM.Model == r.Model && m.LLM.BaseURL != "" {
				urls = append(urls, m.LLM.BaseURL)
				break
			}
		}
	}
	return func(text string) string { return policy.HideModels(text, refs, urls) }
}

// reasonNoMultiReview fails a judge run whose completed result has no
// multi_review block: the result does not say how the reviewers were
// merged, so it is never published as a pass.
const reasonNoMultiReview = "the multi review's result has no multi_review block"

// Why a reviewer with no result was left out (render's Skipped): fixed
// words only, never model text. The full reason is on the run page.
const skipReviewFailed = "its review failed"

// reviewComment is what a run's comment needs from its multi review.
type reviewComment struct {
	// names are the entry names of a judge run's reviewers, in --reviewer
	// order, its judge and the reviewers that gave no result; nil for any
	// other run.
	names *render.MultiReviewNames
	// models are the providers and models of every reviewer attempt and of
	// the judge, to hide.
	models []store.ModelUsed
	// off is the multi review off line of a review that ran as one review
	// because its multi review did not start; "" otherwise.
	off string
	// judged is true for a judge run (it has a review_judges row): its
	// result must say how it merged the reviewers.
	judged bool
	// members and reviewers are a judge run's reviewer attempts (oldest
	// first) and its review_judges.reviewers, for droppedReviewer.
	members   []store.ReviewMember
	reviewers []int
}

// reviewComment reads run's multi review. A judge run (a review_judges
// row) is named by render.MultiReviewNames: every reviewer of
// review_judges.reviewers, in that (--reviewer) order, by the frozen entry
// of its newest attempt with a result (done, or failed with its result
// kept: what the judge was served), else by its chain's first entry; the
// judge by its entry ("" with no judge); and one Skipped per reviewer with
// no result, in fixed words. Every reviewer attempt's model and the judge's
// are hidden; the attempts' models also when there is no judge row (every
// reviewer failed). A run with no judge row whose review has an off row that its
// own claim recorded ran as one review: the off line (Ruling P42). A run
// with neither has nothing, and its comment is today's.
func (e *Engine) reviewComment(ctx context.Context, run store.Run) (reviewComment, error) {
	var rc reviewComment
	if run.Kind != store.KindMR {
		return rc, nil
	}
	// Every reviewer attempt's model is hidden whenever the review has
	// members, judged or not (Ruling P55): a review whose reviewers all
	// failed has no judge row, and its failure text holds each reviewer's
	// reason, which can be the CLI's own error text.
	ms, err := e.Store.ReviewMembers(ctx, run.ID)
	if err != nil {
		return rc, fmt.Errorf("read the multi review's reviewers: %w", err)
	}
	for _, m := range ms {
		if m.State != store.MemberOff && (m.Provider != "" || m.Model != "") {
			rc.models = append(rc.models, store.ModelUsed{Provider: m.Provider, Model: m.Model})
		}
	}
	j, judged, err := e.Store.JudgeOf(ctx, run.ID)
	if err != nil {
		return rc, fmt.Errorf("read the multi review's judge: %w", err)
	}
	if !judged {
		reason, found, err := e.Store.MultiReviewOffReason(ctx, run.ID)
		if err != nil {
			return rc, fmt.Errorf("read why the review is not a multi review: %w", err)
		}
		if found {
			rc.off = policy.MultiReviewOffLine(reason)
		}
		return rc, nil
	}
	rc.judged, rc.members, rc.reviewers = true, ms, j.Reviewers
	names := &render.MultiReviewNames{Reviewers: []string{}}
	for _, n := range j.Reviewers {
		var first, newest, served *store.ReviewMember
		for i := range ms { // oldest first
			m := &ms[i]
			if m.Reviewer != n || m.State == store.MemberOff {
				continue
			}
			if first == nil {
				first = m
			}
			newest = m
			if m.Result != nil && (m.State == store.MemberDone || m.State == store.MemberFailed) {
				served = m
			}
		}
		name := ""
		switch {
		case served != nil:
			name = served.EntryName()
		case first != nil && len(first.Chain.Entries) > 0:
			name = first.Chain.Entries[0].Name
		}
		names.Reviewers = append(names.Reviewers, name)
		if served == nil {
			skipped := render.SkippedReviewer{Name: name, Reason: skipReviewFailed}
			if newest != nil {
				skipped.Reason = skippedWords(newest.FailureReason)
			}
			if skipped.Name == "" {
				skipped.Name = "reviewer " + strconv.Itoa(len(names.Reviewers))
			}
			names.Skipped = append(names.Skipped, skipped)
		}
	}
	if !j.NoJudge {
		names.Judge = j.Entry.Name
		rc.models = append(rc.models, store.ModelUsed{Provider: j.Provider, Model: j.Model})
	}
	rc.names = names
	return rc, nil
}

// checked is o, the outcome of a run, with a judge run's completed result
// turned into a failure when it has no multi_review block, or when it did
// not use a reviewer that has a result (droppedReviewer): such a result is
// never a pass.
func (rc reviewComment) checked(o policy.Outcome, log *slog.Logger) policy.Outcome {
	if !rc.judged || o.Result == nil || o.Result.Status != "completed" {
		return o
	}
	if o.Result.MultiReview == nil {
		log.Warn("the judge's result can't be used: it has no multi_review block")
		return policy.Outcome{FailureReason: reasonUnusableResult + reasonNoMultiReview, CI: o.CI}
	}
	if n, dropped := droppedReviewer(rc.members, rc.reviewers, o.Result.MultiReview); dropped {
		log.Warn("the judge's result can't be used: it did not use a reviewer that has a result", "reviewer", n)
		return policy.Outcome{FailureReason: reasonUnusableResult + droppedReviewerReason(n), CI: o.CI}
	}
	return o
}

// droppedReviewerReason fails a judge run that did not use reviewer n,
// although n has a result.
func droppedReviewerReason(n int) string {
	return fmt.Sprintf("the judge did not use reviewer %d, which has a result", n)
}

// droppedReviewer is the first reviewer of reviewers whose newest attempt
// in ms (oldest first) is done with a stored result, while the judge's
// result mr marks it as not usable or leaves it out. The judge Job then ran
// on part of the results (for example, a fetch reached a pergent.sh with no
// reviewers route), so the result could miss that reviewer's blocking
// findings. dropped is false when the judge used every such reviewer.
func droppedReviewer(ms []store.ReviewMember, reviewers []int, mr *result.MultiReview) (n int, dropped bool) {
	usable := map[int]bool{}
	seen := map[int]bool{}
	for _, r := range mr.Reviewers {
		// A number listed twice is usable only when every entry says so.
		usable[r.Number] = r.Usable && (!seen[r.Number] || usable[r.Number])
		seen[r.Number] = true
	}
	for _, k := range reviewers {
		var newest *store.ReviewMember
		for i := range ms {
			if ms[i].Reviewer == k && ms[i].State != store.MemberOff {
				newest = &ms[i]
			}
		}
		if newest != nil && newest.State == store.MemberDone && newest.Result != nil && !usable[k] {
			return k, true
		}
	}
	return 0, false
}

// skippedWords is why a reviewer gave no result, from its newest attempt's
// failure reason: a skip reason of the split or of its dispatch, or why a
// provider refused its model, as they are; anything else (a reason that can
// hold model text) is skipReviewFailed.
func skippedWords(reason string) string {
	switch reason {
	case skipSame, skipQuota, skipNone,
		chain.ReasonWords(store.ClassQuota), chain.ReasonWords(store.ClassBilling), chain.ReasonWords(store.ClassAuth):
		return reason
	}
	return skipReviewFailed
}

// dismissals are the dismissals of the merge request in the renderer's form.
func (e *Engine) dismissals(ctx context.Context, mr store.MRKey) ([]render.Dismissal, error) {
	stored, err := e.Store.Dismissals(ctx, mr)
	if err != nil {
		return nil, fmt.Errorf("load dismissals: %w", err)
	}
	return actions.RenderDismissals(stored), nil
}

// withdrawRedecided takes the approve bot's approval of the run's head and
// target off when the review is decided as not approved: a dismissal restored,
// or the change a draft again, after the head was approved. An approval of
// another head or target is not this review's to withdraw (the cleanup
// handles it).
//
// The withdrawal is owed until made: it is recorded on the merge request
// first, and a failed attempt doesn't fail the publish (the comment and the
// status are out and right); the approval sweep tries again after the unapprove
// backoff. Only a failure to record it is returned, so the publish is retried.
func (e *Engine) withdrawRedecided(ctx context.Context, plat Platform, run store.Run, log *slog.Logger) error {
	a, ok, err := e.Store.Approval(ctx, run.MR)
	if err != nil {
		return fmt.Errorf("load recorded approval: %w", err)
	}
	if !ok || a.ApprovedSHA != run.HeadSHA || (a.ApprovedTarget != "" && a.ApprovedTarget != run.TargetBranch) {
		return nil
	}
	if err := e.Store.MarkWithdrawPending(ctx, a.MR, a.ApprovedSHA, a.ApprovedTarget); err != nil {
		return fmt.Errorf("record the approval to withdraw: %w", err)
	}
	e.withdrawPending(ctx, plat, a, log)
	return nil
}

// withdrawPending pays one owed withdrawal of approval a. The merge request is
// read first: merged or gone, the record is only cleared, as there is
// nothing to withdraw; a closed one is withdrawn like an open one, as it could
// be reopened with the approval in place; a merge in progress is left for the
// next pass. A
// failure leaves the debt in place and puts it aside for the unapprove
// backoff.
func (e *Engine) withdrawPending(ctx context.Context, plat Platform, a store.Approval, log *slog.Logger) {
	if plat.Forge == nil || plat.Approver == nil {
		log.Debug("not withdrawing the approval: no bots for the instance")
		return
	}
	mr, err := plat.Forge.GetChange(ctx, a.MR.ProjectID, a.MR.IID)
	switch {
	case errors.Is(err, forge.ErrNotFound) || (err == nil && mr.State == forge.StateMerged):
		if err := e.clearApproval(ctx, a); err != nil {
			log.Warn("couldn't forget the approval of a merge request that is merged or gone; will try again", "error", e.redact(err.Error()))
			return
		}
		log.Info("approval forgotten: the merge request is merged or gone")
		return
	case err != nil:
		log.Warn("couldn't read the merge request of an approval to withdraw; will try again", e.unreadableAttrs(ctx, a, err)...)
		return
	case mr.State != forge.StateOpen && mr.State != forge.StateClosed:
		return // "locked": a merge is in progress; look again next time
	}
	if retryAt, err := e.unapprove(ctx, plat.Approver, a); err != nil {
		attrs := []any{"error", e.redact(err.Error())}
		if !retryAt.IsZero() {
			attrs = append(attrs, "retry_at", retryAt)
		}
		log.Warn("couldn't withdraw the approval; will try again", attrs...)
		return
	}
	log.Info("approval withdrawn: the review is no longer approved")
}

// unreadableAttrs are the log attributes of a failure to read the merge
// request of approval a; the failure is recorded as a failed unapprove, so
// the approval waits out the backoff.
func (e *Engine) unreadableAttrs(ctx context.Context, a store.Approval, err error) []any {
	attrs := []any{"error", e.redact(err.Error())}
	if ctx.Err() != nil {
		return attrs
	}
	retryAt, ferr := e.Store.UnapproveFailed(ctx, a.MR, a.ApprovedSHA, a.ApprovedTarget, e.now())
	if ferr != nil {
		return append(attrs, "record_error", e.redact(ferr.Error()))
	}
	if !retryAt.IsZero() {
		attrs = append(attrs, "retry_at", retryAt)
	}
	return attrs
}

// heldBack is why approve didn't approve a review it was asked to.
type heldBack int

const (
	approvalMade heldBack = iota
	// heldDraft: the change became a draft again.
	heldDraft
	// heldMoved: the change was closed or merged, or its head or target
	// branch moved.
	heldMoved
)

const (
	reasonHeldDraft = "No blocking issues; not approved: draft"
	reasonHeldMoved = "No blocking issues; not approved: the change was closed, or its head or target branch moved, before it could be approved"
	// reasonReviewFailed starts the reason of pergent's own error result,
	// naming its step as the watcher's failures do.
	reasonReviewFailed = "the review failed: "
)

// decisionOf is what is recorded on a run for the dashboard: the outcome,
// why, the status set and whether the approve bot approved it.
func decisionOf(o policy.Outcome, d policy.Decision, approved bool, held heldBack) store.RunDecision {
	rd := store.RunDecision{Status: string(d.Status), Approved: approved, Reason: d.Description}
	switch d.Kind {
	case policy.KindBlocking:
		rd.Outcome = store.OutcomeBlocking
	case policy.KindCI:
		rd.Outcome = store.OutcomeCI
	case policy.KindNotApproved:
		rd.Outcome = store.OutcomeNoBlocking
	case policy.KindDraft:
		rd.Outcome = store.OutcomeDraft
	case policy.KindApprove:
		switch {
		case approved:
			rd.Outcome, rd.Reason = store.OutcomeApproved, ""
		case held == heldDraft:
			rd.Outcome, rd.Reason = store.OutcomeDraft, reasonHeldDraft
		default:
			rd.Outcome, rd.Reason = store.OutcomeNoBlocking, reasonHeldMoved
		}
	default: // policy.KindFailed and anything unknown
		rd.Outcome = store.OutcomeFailed
		switch {
		case o.FailureReason != "":
			rd.Reason = o.FailureReason
		case o.Result != nil && o.Result.Status != "completed" && o.Result.Error != nil && o.Result.Error.Message != "":
			// pergent's own error result: the Job failed at the review.
			rd.Reason = reasonReviewFailed + o.Result.Error.Message
		}
	}
	return rd
}

// approveInputs adds to o what decides whether a clean review is approved:
// the change being a draft (read from the platform) and, on GitHub, whose
// approve App or bot can be missing from a repository, the stored project
// saying so (and which of the two the instance uses). On GitLab the approve bot is a user that can always approve.
func (e *Engine) approveInputs(ctx context.Context, plat Platform, run store.Run, o policy.Outcome) (policy.Outcome, error) {
	ch, err := plat.Forge.GetChange(ctx, run.MR.ProjectID, run.MR.IID)
	if err != nil {
		return o, fmt.Errorf("get merge request: %w", err)
	}
	o.Draft = ch.Draft
	if plat.isGitHub() {
		p, found, err := e.Store.Project(ctx, run.MR.Instance, run.MR.ProjectID)
		if err != nil {
			return o, fmt.Errorf("load project: %w", err)
		}
		o.ApproveUnavailable = found && !p.ApproveAvailable
		if inst, ok := e.registry().Get(run.MR.Instance); ok && inst.GitHub != nil {
			o.ApproveBot = inst.GitHub.Approver() == config.ApproverToken
			o.ApproveReviewApp = inst.GitHub.Approver() == config.ApproverReviewApp
		}
	}
	return o, nil
}

// outcome is what the run produced. A stored result is checked again: it has
// to parse and be for the run's own base and head, or the run is decided as a
// failure. A usable result carries the run's own Quiet and comment layout,
// recorded at dispatch, never the repository's current settings. chosen is
// the repository's current CI jobs for the run (chosenCI).
func (e *Engine) outcome(run store.Run, chosen []store.CIJob, log *slog.Logger) policy.Outcome {
	o := e.outcomeOf(run, log)
	// Every outcome carries the run's CI snapshot, a failed review too: the
	// gate holds back whatever else decides, and the comment shows the line.
	o.CI = run.CIJobs
	if len(o.CI) == 0 && len(chosen) > 0 && (o.FailureReason != "" || o.Result == nil) {
		// The run failed before its CI was read (at dispatch, or a retry
		// that gave up): with no snapshot the gate would be skipped, and a
		// neutral failure is success on GitLab. Every chosen job is
		// unreadable, so a blocking one holds the status failed.
		o.CI = unreadableCI(run.HeadSHA, chosen).Results()
	}
	return o
}

// chosenCI is the CI jobs the repository's current settings choose for run
// (ciApplies), nil when the repository wasn't found.
func chosenCI(run store.Run, repo settings.Effective, found bool) []store.CIJob {
	if !found || !ciApplies(run, repo) {
		return nil
	}
	return repo.CIJobs.Jobs
}

func (e *Engine) outcomeOf(run store.Run, log *slog.Logger) policy.Outcome {
	if run.FailureReason != "" || run.Result == nil {
		return policy.Outcome{FailureReason: run.FailureReason}
	}
	r, err := result.Parse(run.Result)
	if err != nil {
		log.Warn("stored result can't be used", "error", err)
		return policy.Outcome{FailureReason: reasonUnusableResult + err.Error()}
	}
	if r.Base != run.BaseSHA || r.Head != run.HeadSHA {
		log.Warn("stored result is for another commit", "result_base", r.Base, "result_head", r.Head)
		return policy.Outcome{FailureReason: reasonUnusableResult + fmt.Sprintf(
			"it is for a different commit (base %q, head %q) than the one reviewed (base %s, head %s)",
			r.Base, r.Head, run.BaseSHA, run.HeadSHA)}
	}
	r.ForRun(run.SkillSources)
	return policy.Outcome{Result: r, Quiet: run.Quiet, Layout: run.CommentLayout}
}

// fileURL links a finding's location to the file at head, on the repository
// whose change page (the pull or merge request URL the platform reported) is
// changeURL. It is nil, so locations stay plain text, when that page is
// unknown or not of the platform's shape.
func fileURL(github bool, changeURL, head string) func(path string, line, endLine int) string {
	sep := "/-/merge_requests/"
	if github {
		sep = "/pull/"
	}
	i := strings.LastIndex(changeURL, sep)
	if i <= 0 {
		return nil
	}
	if github {
		return render.GitHubFileURL(changeURL[:i], head)
	}
	return render.GitLabFileURL(changeURL[:i], head)
}

// upsertComment updates the merge request's pergent comment, or creates it,
// with the review bot. The stored note is tried first; when it was deleted,
// the review bot's note carrying the marker is looked up, and only when there
// is none is a new one created.
func (e *Engine) upsertComment(ctx context.Context, f forge.Forge, run store.Run, body string) error {
	pid, iid := run.MR.ProjectID, run.MR.IID
	stored, err := e.Store.NoteID(ctx, run.MR)
	if err != nil {
		return fmt.Errorf("load note id: %w", err)
	}
	if stored != 0 {
		if commentUnchanged(ctx, f, pid, iid, stored, body) {
			return nil
		}
		err := f.UpdateComment(ctx, pid, iid, stored, body)
		if err == nil {
			return nil
		}
		if !errors.Is(err, forge.ErrNotFound) {
			return err
		}
	}

	noteID, found, err := f.FindComment(ctx, pid, iid, policy.Marker)
	if err != nil {
		return fmt.Errorf("find note: %w", err)
	}
	if found && noteID != stored {
		var err error
		if !commentUnchanged(ctx, f, pid, iid, noteID, body) {
			err = f.UpdateComment(ctx, pid, iid, noteID, body)
		}
		if err != nil && !errors.Is(err, forge.ErrNotFound) {
			return err
		}
		found = err == nil
	} else {
		found = false
	}
	if !found {
		if noteID, err = f.CreateComment(ctx, pid, iid, body); err != nil {
			return fmt.Errorf("create note: %w", err)
		}
	}
	if err := e.Store.SetNoteID(ctx, run.MR, noteID); err != nil {
		return fmt.Errorf("record note id: %w", err)
	}
	return nil
}

// commentUnchanged is true when comment id already holds body, so a republish
// that decided the same comment edits nothing (a CI event that changed no
// result, a retry). A forge that can't read a comment back, a comment that
// can't be read and one that differs are all false: the comment is written.
func commentUnchanged(ctx context.Context, f forge.Forge, projectID, number, id int64, body string) bool {
	r, ok := f.(forge.CommentBodyReader)
	if !ok {
		return false
	}
	got, err := r.CommentBody(ctx, projectID, number, id)
	return err == nil && got == body
}

// approve approves the run's head with the approve bot, only while the merge
// request is open, not a draft, still at that head and still targets the
// run's branch. It reads the merge request again right before approving (the
// read that decided the comment came before the comment and status were
// posted). A head that moved is not an error:
// the review stands for its own commit and the newer head gets its own run.
//
// The approval is recorded before it is made, so an approval that reaches
// GitLab is always known and can be removed when it goes stale, even if
// pergent.sh stops right after it. GitLab refuses a second approval by the
// same user, so a refused approval counts as made when the approve bot
// already approves (a retry after an approval that landed).
//
// It reports whether the approval was made and, when not, why.
func (e *Engine) approve(ctx context.Context, plat Platform, run store.Run, log *slog.Logger) (bool, heldBack, error) {
	if plat.Approver == nil {
		return false, approvalMade, fmt.Errorf("no approve bot for instance %q", run.MR.Instance)
	}
	mr, err := plat.Forge.GetChange(ctx, run.MR.ProjectID, run.MR.IID)
	if err != nil {
		return false, approvalMade, fmt.Errorf("get merge request: %w", err)
	}
	if mr.State != forge.StateOpen || mr.HeadSHA != run.HeadSHA || mr.TargetBranch != run.TargetBranch || mr.Draft {
		log.Info("not approving: the merge request is closed or a draft again, or its head or target branch moved",
			"state", mr.State, "draft", mr.Draft, "mr_head", mr.HeadSHA, "mr_target", mr.TargetBranch, "run_target", run.TargetBranch)
		if mr.State == forge.StateOpen && mr.HeadSHA == run.HeadSHA && mr.TargetBranch == run.TargetBranch {
			return false, heldDraft, nil
		}
		return false, heldMoved, nil
	}

	sctx, cancel := settleCtx(ctx)
	err = e.Store.SetApprovedSHA(sctx, run.MR, run.HeadSHA, run.TargetBranch)
	cancel()
	if err != nil {
		return false, approvalMade, fmt.Errorf("record approval: %w", err)
	}

	err = plat.Approver.Approve(ctx, run.MR.ProjectID, run.MR.IID, run.HeadSHA)
	if errors.Is(err, forge.ErrHeadMoved) {
		log.Info("not approving: the merge request head moved")
		return false, heldMoved, nil
	}
	if err != nil {
		if approved, lerr := plat.Approver.HasApproved(ctx, run.MR.ProjectID, run.MR.IID, run.HeadSHA); lerr == nil && approved {
			log.Info("the approve bot already approves the merge request", "refused_with", e.redact(err.Error()))
			return true, approvalMade, nil
		}
		return false, approvalMade, fmt.Errorf("approve: %w", err)
	}
	return true, approvalMade, nil
}

// retryPublish records a failed publish; the run is tried again after the
// backoff, or becomes publish_failed on the 10th failure. A run superseded
// meanwhile can't be retried, and that is fine.
//
// On the give-up, the store records in the same statement that the approval of
// the run's head is to be withdrawn; giveUp then makes the best-effort calls,
// each within a settle context of its own, so a slow platform call can't take
// the time of the next.
func (e *Engine) retryPublish(ctx context.Context, run store.Run, text string, log *slog.Logger) {
	sctx, cancel := settleCtx(ctx)
	notBefore := e.now().Add(publishBackoff(run.Attempts))
	gaveUp, err := e.Store.PublishRetry(sctx, run.ID, text, notBefore)
	if err == nil && gaveUp {
		cancel()
		log.Error("couldn't publish the review; giving up", "attempts", run.Attempts+1, "error", text)
		e.giveUp(ctx, run, log)
		return
	}
	defer cancel()
	if err == nil {
		log.Warn("couldn't publish the review; will retry", "attempt", run.Attempts+1, "retry_at", notBefore, "error", text)
		return
	}
	e.publishNotPutBack(sctx, run, err, text, log)
}

// postponePublish puts off the publish of a run that did not fail: it is tried
// again after publishBackoffBase, with the attempts it has. It is never due at
// once: many such runs would fill each pass (publishBatch) and hold up the other
// instances.
func (e *Engine) postponePublish(ctx context.Context, run store.Run, text string, log *slog.Logger) {
	sctx, cancel := settleCtx(ctx)
	defer cancel()
	notBefore := e.now().Add(publishBackoffBase)
	if err := e.Store.PostponePublish(sctx, run.ID, notBefore); err != nil {
		e.publishNotPutBack(sctx, run, err, text, log)
		return
	}
	log.Info("the review waits for a later publish pass; no try is counted", "retry_at", notBefore, "reason", text)
}

// publishNotPutBack logs that the store didn't take back a run that wasn't
// published (err), because of text. A run superseded meanwhile is no error.
func (e *Engine) publishNotPutBack(ctx context.Context, run store.Run, err error, text string, log *slog.Logger) {
	if r, ok, rerr := e.Store.Run(ctx, run.ID); rerr == nil && ok && r.State != store.Reported {
		log.Info("run changed while it was published; not retrying", "state", r.State, "error", text)
		return
	}
	log.Error("couldn't record the failed publish", "error", e.redact(err.Error()), "publish_error", text)
}

// giveUp is what is done once, on the transition of a run to publish_failed,
// after the store has recorded the withdrawal of the approval of its head as
// owed (PublishRetry). Each step is best effort and has its own settle
// context: the approval of that head and target is withdrawn (a failed
// review must not leave an approval standing on its commit; the approval
// sweep tries again what fails here), and one final status is set on the
// head so a required check isn't left running (GitHub's Check Run stays
// in_progress from dispatch otherwise): the repository's failure_status, or
// failed when its settings can't be read or it is gone, and neutral for a
// repository with blocking_status neutral (gaveUpStatus).
// Nothing is approved. An API review
// has none of these: its callback is queued instead, best effort.
func (e *Engine) giveUp(ctx context.Context, run store.Run, log *slog.Logger) {
	if run.Kind == store.KindAPI {
		// No approval and no commit status: the review reads as failed, and
		// its callback says so.
		sctx, cancel := settleCtx(ctx)
		defer cancel()
		if err := e.Store.EnqueueAPICallback(sctx, run.ID); err != nil {
			log.Error("couldn't queue the callback of the review that wasn't published", "error", e.redact(err.Error()))
		}
		return
	}
	plat, ok := e.Platforms.Get(run.MR.Instance)
	if !ok || plat.Forge == nil {
		log.Warn("couldn't set the final status: no bots for the instance")
		return
	}
	// First the withdrawal, which matters; marking it again is harmless.
	wctx, wcancel := settleCtx(ctx)
	if err := e.withdrawRedecided(wctx, plat, run, log); err != nil {
		log.Error("couldn't read the approval to withdraw after giving up; the sweep will", "error", e.redact(err.Error()))
	}
	wcancel()

	rctx, rcancel := settleCtx(ctx)
	status, description := e.gaveUpStatus(rctx, run, log)
	if err := e.Store.SetGaveUpStatus(rctx, run.ID, string(status)); err != nil {
		// Only the dashboard's account of the status is lost: it says failed.
		log.Warn("couldn't record the final status of the review that wasn't posted", "error", e.redact(err.Error()))
	}
	rcancel()

	sctx, cancel := settleCtx(ctx)
	defer cancel()
	if err := e.setStatus(sctx, plat, run, status, description); err != nil {
		log.Warn("couldn't set the final status of the review that wasn't posted", "error", e.redact(err.Error()))
	}
}

// gaveUpStatus is the final status of a run that gave up, with its
// description. Settings that can't be read and a repository that is gone
// give failed. Otherwise it is the repository's failure_status
// (gaveUpFailureStatus), and a failed one is neutral, with " · not blocking
// merge" after the description, when the repository's blocking_status is
// neutral: its status is never failed.
func (e *Engine) gaveUpStatus(ctx context.Context, run store.Run, log *slog.Logger) (forge.StatusState, string) {
	repo, ok, err := e.settings().Get(ctx, run.MR.Instance, run.ProjectPath)
	if err != nil {
		log.Warn("couldn't read the repository settings; the final status is failed", "error", e.redact(err.Error()))
		return forge.StatusFailed, gaveUpDescription
	}
	if !ok {
		return forge.StatusFailed, gaveUpDescription
	}
	status := e.gaveUpFailureStatus(ctx, run, repo, log)
	if status == forge.StatusFailed && repo.BlockingStatus == config.BlockingStatusNeutral {
		return forge.StatusNeutral, policy.NotBlockingMerge(gaveUpDescription)
	}
	return status, gaveUpDescription
}

// gaveUpFailureStatus is the repository's failure_status for a run that gave
// up, as for any review that couldn't be done. It is neutral only when the
// repository asks for neutral and the run's stored result has no blocking
// findings (blocking findings are failed whatever failure_status says).
// Anything else fails closed: a result that can't be read again, and the
// result of an incremental or some-skills run that was never merged with the
// rest of the review, whose missing part could hold blocking findings.
// Dismissals are not read, so a dismissed finding still counts here.
func (e *Engine) gaveUpFailureStatus(ctx context.Context, run store.Run, repo settings.Effective, log *slog.Logger) forge.StatusState {
	if repo.FailureStatus != config.FailureStatusNeutral {
		return forge.StatusFailed
	}
	// The publish stores the merged result before it posts: read it again.
	stored, found, err := e.Store.Run(ctx, run.ID)
	if err != nil || !found {
		if err != nil {
			log.Warn("couldn't read the run again; the final status is failed", "error", e.redact(err.Error()))
		}
		return forge.StatusFailed
	}
	if stored.FailureReason == "" && stored.Result != nil && (stored.Incremental || len(stored.SkillSubset) > 0) {
		r, err := result.Parse(stored.Result)
		if err == nil && r.Status == "completed" && !r.Merged && r.MergeNote == "" {
			return forge.StatusFailed
		}
	}
	// Blocking findings and a blocking CI job that isn't passed are never
	// softened to neutral, which GitLab reads as success. A judge result
	// with no multi review fields is a failure here too.
	rc, err := e.reviewComment(ctx, stored)
	if err != nil {
		log.Warn("couldn't read the multi review; the final status is failed", "error", e.redact(err.Error()))
		return forge.StatusFailed
	}
	o := rc.checked(e.outcome(stored, chosenCI(stored, repo, true), log), log)
	if policy.Decide(o, config.FailureStatusNeutral, config.BlockingStatusFailed).Kind == policy.KindBlocking || len(ci.Blocking(o.CI)) > 0 {
		return forge.StatusFailed
	}
	return forge.StatusNeutral
}

// CleanupOnce deletes the Jobs of superseded runs (keeping each one's log
// first, best effort, within 10 s), sets their commit status
// to canceled when they had been dispatched, supersedes a multi review's
// members whose run no longer waits for them and deletes the Jobs of
// superseded members the same way (with no status: a member never sets
// one), and
// removes the approve bot's
// approvals of a head or target branch that is no longer the MR's newest
// run's, and every approval it holds in a repository whose "approve clean
// reviews" is turned off. Anything that fails is left for a later pass: a
// run for the next one, an approval the bot couldn't remove for after its
// backoff (30 s × 2^failures, at most 5 minutes), as a refused removal would
// otherwise cost GitHub calls on every pass. The returned error joins
// failures to list the work.
func (e *Engine) CleanupOnce(ctx context.Context) error {
	var errs []error
	runs, err := e.Store.RunsToCleanUp(ctx)
	if err != nil {
		errs = append(errs, fmt.Errorf("cleanup: list superseded runs: %w", err))
	}
	for _, run := range runs {
		if ctx.Err() != nil {
			return errors.Join(errs...)
		}
		if e.actorDeleteWaits(run.Runner, run.JobName) {
			continue
		}
		log := e.log().With("run", run.ID, "instance", run.MR.Instance, "project", run.ProjectPath,
			"mr", run.MR.IID, "head", run.HeadSHA)
		if err := e.cleanUp(ctx, run, log); err != nil {
			log.Warn("couldn't clean up the superseded run; will try again", "error", e.redact(err.Error()))
		}
	}
	if err := e.cleanUpMembers(ctx); err != nil {
		errs = append(errs, err)
	}
	if ctx.Err() != nil {
		return errors.Join(errs...)
	}

	stale, err := e.Store.StaleApprovals(ctx, e.now())
	if err != nil {
		errs = append(errs, fmt.Errorf("cleanup: list stale approvals: %w", err))
	}
	tried := make(map[store.Approval]bool, len(stale))
	for _, a := range stale {
		if ctx.Err() != nil {
			return errors.Join(errs...)
		}
		tried[a] = true
		e.withdraw(ctx, a, "stale approval removed", "couldn't remove the stale approval; will try again")
	}

	// Listed after the stale ones were handled: one whose removal just
	// failed is in its backoff, one removed is gone.
	off, err := e.approvalOffApprovals(ctx)
	if err != nil {
		errs = append(errs, err)
	}
	for _, a := range off {
		if ctx.Err() != nil {
			break
		}
		if tried[a] {
			continue
		}
		e.withdrawApprovalOff(ctx, a)
	}
	return errors.Join(errs...)
}

// withdrawApprovalOff withdraws approval a of a repository with approval
// turned off, reading its merge request first as the approval sweep does:
// merged or gone, the record is only cleared, as there is nothing to
// withdraw; a merge in progress is left for the next pass. A failure to read
// it waits out the unapprove backoff.
func (e *Engine) withdrawApprovalOff(ctx context.Context, a store.Approval) {
	log := e.log().With("instance", a.MR.Instance, "project_id", a.MR.ProjectID, "mr", a.MR.IID, "approved", a.ApprovedSHA)
	plat, ok := e.Platforms.Get(a.MR.Instance)
	if !ok || plat.Forge == nil || plat.Approver == nil {
		log.Debug("skipping the approval: no bots for the instance")
		return
	}
	mr, err := plat.Forge.GetChange(ctx, a.MR.ProjectID, a.MR.IID)
	switch {
	case errors.Is(err, forge.ErrNotFound) || (err == nil && mr.State == forge.StateMerged):
		if err := e.clearApproval(ctx, a); err != nil {
			log.Warn("couldn't forget the approval of a merged merge request; will try again", "error", e.redact(err.Error()))
			return
		}
		log.Info("approval forgotten: the merge request is merged or gone")
		return
	case err != nil:
		log.Warn("couldn't read the merge request of an approval to withdraw; will try again", e.unreadableAttrs(ctx, a, err)...)
		return
	case mr.State != forge.StateOpen && mr.State != forge.StateClosed:
		return // "locked": a merge is in progress; look again next time
	}
	e.withdraw(ctx, a, "approval withdrawn: approval is turned off for the repository",
		"couldn't withdraw the approval of a repository with approval turned off; will try again")
}

// withdraw removes the approve bot's approval a and logs done, or failed
// with when it is tried again. An instance without an approve bot (removed
// from the config) is skipped quietly: it stays listed on every pass.
func (e *Engine) withdraw(ctx context.Context, a store.Approval, done, failed string) {
	log := e.log().With("instance", a.MR.Instance, "project_id", a.MR.ProjectID, "mr", a.MR.IID, "approved", a.ApprovedSHA)
	plat, ok := e.Platforms.Get(a.MR.Instance)
	if !ok || plat.Approver == nil {
		log.Debug("skipping the approval: no approve bot for the instance")
		return
	}
	if retryAt, err := e.unapprove(ctx, plat.Approver, a); err != nil {
		attrs := []any{"error", e.redact(err.Error())}
		if !retryAt.IsZero() {
			attrs = append(attrs, "retry_at", retryAt)
		}
		log.Warn(failed, attrs...)
		return
	}
	log.Info(done)
}

// cleanUpMembers supersedes a multi review's live members whose run no
// longer waits for them (a push, a close or a supersede took it), then
// deletes the Job of every superseded member not yet cleaned up, keeping its
// log first, best effort and once. Its Secret and ConfigMap go with the Job,
// as a run's do. A member that fails is left for the next pass.
func (e *Engine) cleanUpMembers(ctx context.Context) error {
	var errs []error
	if n, err := e.Store.SupersedeOrphanReviewMembers(ctx); err != nil {
		errs = append(errs, fmt.Errorf("cleanup: supersede orphan reviewers: %w", err))
	} else if n > 0 {
		e.log().Info("superseded reviewers whose run is gone", "members", n)
	}
	ms, err := e.Store.ReviewMembersToCleanUp(ctx)
	if err != nil {
		errs = append(errs, fmt.Errorf("cleanup: list superseded reviewers: %w", err))
	}
	for _, m := range ms {
		if ctx.Err() != nil {
			break
		}
		if e.actorDeleteWaits(m.Runner, m.JobName) {
			continue
		}
		log := e.log().With("run", m.RunID, "member", m.ID, "reviewer", m.Reviewer)
		if err := e.cleanUpMember(ctx, m, log); err != nil {
			log.Warn("couldn't clean up the superseded reviewer; will try again", "error", e.redact(err.Error()))
		}
	}
	return errors.Join(errs...)
}

// deleteUnrecorded deletes the Job that a launch may have left for the run or
// the reviewer id, whose row names none. When the term ends between the create
// and MarkDispatched, the cleanup of that launch is refused and the Job can stay
// suspended, with its Secret. Nothing in Kubernetes ends it: a suspended Job has
// no deadline that runs, and it never finishes. A row that was never claimed had
// no launch.
//
// It asks Kubernetes only. The row names the runner of a launch that was
// recorded, not of this one. On Substrate the open actor run remembers the
// launch, and the sweep deletes by it.
func (e *Engine) deleteUnrecorded(ctx context.Context, id string, claimed bool) error {
	if !claimed || e.noCluster(store.RunnerKubernetes) {
		return nil
	}
	return e.DeleteAgentJob(ctx, store.RunnerKubernetes, kube.JobName(id))
}

// cleanUpMember deletes superseded member m's Job, if it has one, and
// records it is cleaned up. It sets no status. An actor that still has to exit
// is left for a later pass (awaitExit).
func (e *Engine) cleanUpMember(ctx context.Context, m store.ReviewMember, log *slog.Logger) error {
	if m.JobName != "" {
		job, log := e.memberJob(m, false), log.With("job", m.JobName)
		obs, wait := e.awaitExit(ctx, job, m.ReportedAt)
		if wait {
			return nil
		}
		e.captureJobLog(ctx, job, obs, log, supersededLogTimeout)
		if err := e.DeleteAgentJob(ctx, m.Runner, m.JobName); err != nil {
			return err
		}
	} else if err := e.deleteUnrecorded(ctx, m.ID, m.Claimed); err != nil {
		return err
	}
	if err := e.Store.MarkReviewMemberCleanedUp(ctx, m.ID); err != nil {
		return fmt.Errorf("mark cleaned up: %w", err)
	}
	log.Info("superseded reviewer cleaned up", "job", m.JobName)
	return nil
}

// cleanUp deletes superseded run's Job, if it has one, sets the canceled
// status unless a newer run owns it, and records the run is cleaned up. An actor
// that still has to exit is left, with all of that, for a later pass (awaitExit).
func (e *Engine) cleanUp(ctx context.Context, run store.Run, log *slog.Logger) error {
	if run.JobName != "" {
		log := log.With("job", run.JobName)
		obs, wait := e.awaitExit(ctx, e.runJob(run), run.ReportedAt)
		if wait {
			return nil
		}
		// Its log goes with the Job: keep it first, best effort and once.
		e.captureLogWithin(ctx, run, obs, log, supersededLogTimeout)
		if err := e.DeleteAgentJob(ctx, run.Runner, run.JobName); err != nil {
			return err
		}
	} else if err := e.deleteUnrecorded(ctx, run.ID, run.Claimed); err != nil {
		return err
	}
	// An API review has no commit status to cancel.
	if !run.DispatchedAt.IsZero() && run.Kind != store.KindAPI {
		// A newer run of the same head (a full review replacing an
		// incremental one) owns the commit status: cancelling this one would
		// overwrite that run's.
		newer, err := e.Store.NewerRunOfHead(ctx, run)
		if err != nil {
			return fmt.Errorf("look for a newer run of the head: %w", err)
		}
		plat, ok := e.Platforms.Get(run.MR.Instance)
		switch {
		case newer:
			log.Debug("not setting the canceled status: a newer run of the head owns it")
		case ok && plat.Forge != nil:
			if err := e.setStatus(ctx, plat, run, forge.StatusCanceled, supersededDescription); err != nil {
				return fmt.Errorf("set canceled status: %w", err)
			}
		default:
			// The instance was removed from the config: nothing can be
			// posted there any more, so don't keep trying.
			log.Warn("not setting the canceled status: no bots for the instance")
		}
	}
	if err := e.Store.MarkCleanedUp(ctx, run.ID); err != nil {
		return fmt.Errorf("mark cleaned up: %w", err)
	}
	log.Info("superseded run cleaned up", "job", run.JobName)
	return nil
}

// unapprove removes the approve bot's stale approval, then clears the record
// only if it still names the stale commit: an approval of a newer head
// recorded meanwhile is kept. When the bot can't remove it, the record is
// kept and put aside until the returned time (zero when the record changed
// meanwhile, or pergent.sh is shutting down: that failure isn't the
// platform's and doesn't count).
func (e *Engine) unapprove(ctx context.Context, ap forge.Approver, a store.Approval) (time.Time, error) {
	if err := ap.Unapprove(ctx, a.MR.ProjectID, a.MR.IID); err != nil {
		err = fmt.Errorf("unapprove: %w", err)
		if ctx.Err() != nil {
			return time.Time{}, err
		}
		retryAt, ferr := e.Store.UnapproveFailed(ctx, a.MR, a.ApprovedSHA, a.ApprovedTarget, e.now())
		if ferr != nil {
			return time.Time{}, errors.Join(err, fmt.Errorf("record the failed unapprove: %w", ferr))
		}
		return retryAt, err
	}
	if err := e.Store.ClearApprovedSHA(ctx, a.MR, a.ApprovedSHA, a.ApprovedTarget); err != nil {
		return time.Time{}, fmt.Errorf("clear recorded approval: %w", err)
	}
	return time.Time{}, nil
}

// redact removes the secrets the engine knows from text bound for the store
// or a log. The GitLab clients already mask their own tokens.
func (e *Engine) redact(text string) string { return e.registry().Redact(text) }
