package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/forge"
	"github.com/gopaytech/pergent.sh/internal/knowledge"
	"github.com/gopaytech/pergent.sh/internal/policy"
	"github.com/gopaytech/pergent.sh/internal/settings"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// The knowledge base: a review gets the docs that the description of its change
// links to. The read can take a minute, and one loop starts every review, so
// the review goes back to the queue, a goroutine reads, and the next dispatch
// takes what it left in memory. The docs are extra: nothing here fails a review
// or holds it longer than the limit.

// KnowledgeReader reads the docs of a plan (knowledge.Reader).
type KnowledgeReader interface {
	Read(ctx context.Context, p *knowledge.Plan) []knowledge.Doc
}

const (
	// knowledgeReadLimit is the time for the checks and the read together.
	knowledgeReadLimit = 60 * time.Second
	// knowledgeGrace is how much longer a review waits: a read closes its
	// sessions after its limit.
	knowledgeGrace = 5 * time.Second
	// knowledgeKeep is how long what a read left stays in memory, for the later
	// attempts, the backup models and the reviewers of the same review.
	knowledgeKeep = time.Hour
)

// The notes of a review that read no doc. knowledge.NotePublic and
// config.KnowledgeBaseImageNote are 2 more.
const (
	knowledgeNoteVisibility = "No doc was read: could not check the repository's visibility"
	knowledgeNoteNoAccess   = "No doc was read: the author has no write access"
	knowledgeNoteAccess     = "No doc was read: could not check the author's access"
	knowledgeNoteLimit      = "No doc was read: the 60-second limit was reached"
	knowledgeNoteInternal   = "No doc was read: pergent.sh had an internal error"
)

// knowledgeDroppedMsg is logged when the inputs have no room for
// knowledge-base.md.
const knowledgeDroppedMsg = "reviewing without the linked docs: the inputs are too large for them"

// knowledgeResult is what a review gets: the file, nil without a doc, and the
// rows and the note its run records. The file holds the text of the docs, so it
// stays in memory.
type knowledgeResult struct {
	file []byte
	rows []knowledge.Row
	note string
}

// knowledgeReads holds the reads of the reviews, by the ID of a review's first
// run. The engine loop starts and takes them; a goroutine only finishes its own.
type knowledgeReads struct {
	mu       sync.Mutex
	byReview map[string]*knowledgeRead
	// running counts the goroutines, for EndTerm.
	running sync.WaitGroup
}

// knowledgeRead is one read. knowledgeReads.mu guards its fields.
type knowledgeRead struct {
	// deadline is when the review goes on without the docs.
	deadline time.Time
	// waiting holds who went back to the queue for this read: the ID of a run or
	// a reviewer, and the ID of the run that releases it. Each holds a slot of
	// jobs.max_running.
	waiting map[string]string
	done    bool
	doneAt  time.Time
	result  knowledgeResult
	// leftOut says that the run could not store the rows, or had no room for the
	// docs. Its reviewers then get no file either: the review's page does not say
	// that it read the docs.
	leftOut bool
}

// take returns the read of review for id, which no longer waits for it. It is
// nil without one. A read that is not done at its deadline ends here with the
// note about the limit, for every attempt and reviewer alike: what its goroutine
// leaves later is not used. Until then wait is the time to wait to, and
// otherwise zero.
func (k *knowledgeReads) take(review, id string, now time.Time) (r *knowledgeRead, wait time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	r = k.byReview[review]
	if r == nil {
		return nil, time.Time{}
	}
	delete(r.waiting, id)
	if !r.done && now.Before(r.deadline) {
		return r, r.deadline
	}
	r.end(knowledgeResult{note: knowledgeNoteLimit}, now)
	return r, time.Time{}
}

// add starts the read of review.
func (k *knowledgeReads) add(review string, deadline time.Time) *knowledgeRead {
	k.mu.Lock()
	defer k.mu.Unlock()
	r := &knowledgeRead{deadline: deadline, waiting: map[string]string{}}
	if k.byReview == nil {
		k.byReview = map[string]*knowledgeRead{}
	}
	k.byReview[review] = r
	return r
}

// wait notes that id went back to the queue for r. release is the run that
// makes it due (store.ReleaseKnowledgeWait).
func (k *knowledgeReads) wait(r *knowledgeRead, id, release string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	r.waiting[id] = release
}

// finish ends r with result, unless its deadline ended it before.
func (k *knowledgeReads) finish(r *knowledgeRead, result knowledgeResult, now time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	r.end(result, now)
}

func (r *knowledgeRead) end(result knowledgeResult, now time.Time) {
	if !r.done {
		r.done, r.doneAt, r.result = true, now, result
	}
}

// resultOf is what r, which is done, left.
func (k *knowledgeReads) resultOf(r *knowledgeRead) knowledgeResult {
	k.mu.Lock()
	defer k.mu.Unlock()
	return r.result
}

// recorded notes whether the run could store the rows of r.
func (k *knowledgeReads) recorded(r *knowledgeRead, ok bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	r.leftOut = !ok
}

// dropped notes that the run of review had no room for the docs.
func (k *knowledgeReads) dropped(review string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if r := k.byReview[review]; r != nil {
		r.leftOut = true
	}
}

// reviewerFile is the file a reviewer gets of r, which is done.
func (k *knowledgeReads) reviewerFile(r *knowledgeRead) []byte {
	k.mu.Lock()
	defer k.mu.Unlock()
	if r.leftOut {
		return nil
	}
	return r.result.file
}

// held is how many slots of jobs.max_running the waiting runs and reviewers
// hold. At its deadline a run is due and claims a slot itself.
func (k *knowledgeReads) held(now time.Time) int {
	k.mu.Lock()
	defer k.mu.Unlock()
	n := 0
	for _, r := range k.byReview {
		if now.Before(r.deadline) {
			n += len(r.waiting)
		}
	}
	return n
}

// due returns the reads that are done and that someone still waits for, with
// the runs to release.
func (k *knowledgeReads) due() map[*knowledgeRead][]string {
	k.mu.Lock()
	defer k.mu.Unlock()
	out := map[*knowledgeRead][]string{}
	for _, r := range k.byReview {
		if r.done && len(r.waiting) > 0 {
			// The reviewers of one review name the same run.
			out[r] = slices.Compact(slices.Sorted(maps.Values(r.waiting)))
		}
	}
	return out
}

// released notes that nobody waits for r any more.
func (k *knowledgeReads) released(r *knowledgeRead) {
	k.mu.Lock()
	defer k.mu.Unlock()
	clear(r.waiting)
}

// dropOld forgets the reads that were done knowledgeKeep ago, and those that
// nobody took and that never ended.
func (k *knowledgeReads) dropOld(now time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	maps.DeleteFunc(k.byReview, func(_ string, r *knowledgeRead) bool {
		ended := r.deadline
		if r.done {
			ended = r.doneAt
		}
		return now.Sub(ended) >= knowledgeKeep
	})
}

// forget empties the map. A read that still runs finishes for nobody.
func (k *knowledgeReads) forget() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.byReview = nil
}

// releaseKnowledge makes the runs and reviewers whose docs are read due at once,
// and forgets old reads. It is the first step of a pass, so the dispatch after
// it starts them. What the store refuses stays for the next pass, and a review
// is due at its deadline anyway.
func (e *Engine) releaseKnowledge(ctx context.Context) error {
	var errs []error
	for r, runs := range e.knowledgeReads.due() {
		if err := e.Store.ReleaseKnowledgeWait(ctx, runs, e.now()); err != nil {
			errs = append(errs, fmt.Errorf("release the reviews whose docs are read: %w", err))
			continue
		}
		e.knowledgeReads.released(r)
	}
	e.knowledgeReads.dropOld(e.now())
	return errors.Join(errs...)
}

// knowledgeLine is the line of the comment about the linked docs that run read,
// "" for none. o is the outcome of the run: only the comment of a review has the
// line, so for a failure the rows are not read. The publish waits for this read,
// as for that of the footer's text. When it fails, the comment has no line and
// the read is not tried again.
func (e *Engine) knowledgeLine(ctx context.Context, run store.Run, o policy.Outcome, log *slog.Logger) string {
	if o.Result == nil || o.Result.Status != "completed" || len(o.Result.Skills) == 0 {
		return ""
	}
	rows, _, err := e.Store.RunKnowledge(ctx, run.ID)
	if err != nil {
		log.Warn("couldn't read which linked docs the review read", "error", e.redact(err.Error()))
		return ""
	}
	// Again, for a key that was added after the rows were stored: the line cuts
	// a name, and half of a key would pass the redaction of the comment.
	return knowledge.CommentLine(knowledge.Redact(rows, e.redact))
}

// reviewID is the ID of the first run of the review. A later attempt and a
// backup model are runs of their own.
func (d *dispatcher) reviewID() string {
	if d.run.AttemptOf != nil {
		return *d.run.AttemptOf
	}
	return d.run.ID
}

// knowledge returns the docs that the description of mr links to, as
// knowledge-base.md, nil without one. With waiting the run, or in stageMember
// the reviewer, went back to the queue until they are read. What the review
// read, or why it read nothing, is stored on the run. A trouble with the docs is
// only logged; err is the store's when the run could not be put back, which
// WatchOnce does later.
func (d *dispatcher) knowledge(ctx context.Context, plat Platform, repo settings.Effective, mr forge.Change) (file []byte, waiting bool, err error) {
	e := d.e
	if e.Knowledge == nil || d.stage == stageJudge {
		return nil, false, nil
	}
	reads := &e.knowledgeReads
	review := d.reviewID()
	id, release := d.run.ID, d.run.ID
	if d.isMember() {
		id, release = d.member.ID, d.member.RunID
	}

	read, until := reads.take(review, id, e.now())
	switch {
	case read != nil && !until.IsZero():
		if err := d.postpone(ctx, until); err != nil {
			return nil, false, err
		}
		reads.wait(read, id, release)
		return nil, true, nil
	case read != nil && d.isMember():
		return reads.reviewerFile(read), false, nil
	case read != nil:
		result := reads.resultOf(read)
		ok := d.recordKnowledge(ctx, result)
		reads.recorded(read, ok)
		if !ok {
			return nil, false, nil
		}
		return result.file, false, nil
	}

	plan, note := d.planKnowledge(ctx, repo, mr)
	if plan == nil && note == "" {
		d.clearKnowledge(ctx)
		return nil, false, nil
	}
	if plan != nil && plan.Reads() > 0 {
		if note = config.KnowledgeBaseImageNote(e.Config.Jobs.Image); note != "" {
			plan = nil
		}
	}
	if plan == nil || plan.Reads() == 0 {
		result := knowledgeResult{note: note}
		if plan != nil {
			result.rows = plan.Rows()
		}
		if !d.isMember() {
			d.recordKnowledge(ctx, result)
		}
		return nil, false, nil
	}

	limit := e.knowledgeLimit
	if limit == 0 {
		limit = knowledgeReadLimit
	}
	deadline := e.now().Add(limit + knowledgeGrace)
	if err := d.postpone(ctx, deadline); err != nil {
		return nil, false, err
	}
	read = reads.add(review, deadline)
	reads.wait(read, id, release)
	d.startKnowledge(ctx, read, limit, plat, mr, plan)
	return nil, true, nil
}

// startKnowledge reads the docs of plan in a goroutine, which ends with ctx, and
// then wakes the loop.
func (d *dispatcher) startKnowledge(ctx context.Context, read *knowledgeRead, limit time.Duration, plat Platform, mr forge.Change, plan *knowledge.Plan) {
	reads := &d.e.knowledgeReads
	reads.running.Add(1)
	go func() {
		defer reads.running.Done()
		reads.finish(read, d.readKnowledge(ctx, limit, plat, mr, plan), d.e.now())
		d.e.Wake()
	}()
}

// knowledgeLinks are the links to read: those of the description, and for a
// reviewer those that its run says it read. A reviewer reads again only when
// nothing is in memory any more, after a restart or an hour, and the review's
// page shows the rows of the run. So a reviewer never has a doc that the page
// does not name, such as one that failed for the run or whose link came later.
// The other way round is accepted: the page can name a doc that a reviewer does
// not have, because its own read failed or its own inputs were too large.
func (d *dispatcher) knowledgeLinks(ctx context.Context, mr forge.Change) ([]string, error) {
	if !d.isMember() {
		return knowledge.Links(mr.Title, mr.Description), nil
	}
	rows, _, err := d.e.Store.RunKnowledge(ctx, d.run.ID)
	if err != nil {
		return nil, err
	}
	var links []string
	for _, r := range rows {
		if r.Result == knowledge.ResultRead {
			links = append(links, r.Link)
		}
	}
	return links, nil
}

// planKnowledge works out what to read. The plan is nil when no link is there,
// no team owns the repository or the team has no source, and after an error,
// which is logged. note is set only after a panic: links are text that anyone
// can write, and one must not stop the loop that starts every review.
func (d *dispatcher) planKnowledge(ctx context.Context, repo settings.Effective, mr forge.Change) (plan *knowledge.Plan, note string) {
	defer func() {
		if recover() != nil {
			d.knowledgePanicked()
			plan, note = nil, knowledgeNoteInternal
		}
	}()
	links, err := d.knowledgeLinks(ctx, mr)
	if err != nil {
		d.warnKnowledge("reviewing without the linked docs: what the review read can't be read", err)
		return nil, ""
	}
	if len(links) == 0 {
		return nil, ""
	}
	st := d.e.Store
	team, owned, err := st.OwnerTeam(ctx, repo.Instance, repo.Project)
	if err != nil {
		d.warnKnowledge("reviewing without the linked docs: the owner team can't be read", err)
		return nil, ""
	}
	if !owned {
		return nil, ""
	}
	stored, err := st.KnowledgeSourcesFor(ctx, team)
	if err != nil {
		d.warnKnowledge("reviewing without the linked docs: the knowledge sources can't be read", err)
		return nil, ""
	}
	if len(stored) == 0 {
		return nil, ""
	}
	off, err := st.KnowledgeOff(ctx, repo.Instance, repo.Project)
	if err != nil {
		d.warnKnowledge("reviewing without the linked docs: what the repository switched off can't be read", err)
		return nil, ""
	}
	sources := make([]knowledge.Source, len(stored))
	for i, k := range stored {
		sources[i] = k.Open(d.e.Box.Open)
	}
	return knowledge.NewPlan(links, sources, off), ""
}

// readKnowledge checks that the repository is not public and that the author of
// the change can write to it, and then reads the docs, all within limit. It runs
// in its own goroutine and writes nothing to the database. A panic gives a note:
// the review waits for this result.
func (d *dispatcher) readKnowledge(ctx context.Context, limit time.Duration, plat Platform, mr forge.Change, plan *knowledge.Plan) (result knowledgeResult) {
	defer func() {
		if recover() != nil {
			d.knowledgePanicked()
			result = knowledgeResult{note: knowledgeNoteInternal}
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()

	vis, err := plat.Forge.Visibility(ctx, d.run.ProjectPath)
	if err != nil {
		d.warnKnowledge("no linked doc is read: the repository's visibility can't be read", err)
		return knowledgeResult{note: knowledgeNoteVisibility}
	}
	switch vis {
	case forge.VisPrivate, forge.VisInternal:
	case forge.VisPublic:
		return knowledgeResult{note: knowledge.NotePublic}
	default:
		return knowledgeResult{note: knowledgeNoteVisibility}
	}
	if mr.AuthorID == 0 {
		// The account is gone (authorTrust).
		return knowledgeResult{note: knowledgeNoteNoAccess}
	}
	access, err := plat.Forge.AccessLevel(ctx, d.run.MR.ProjectID, mr.Author, mr.AuthorID)
	if err != nil {
		d.warnKnowledge("no linked doc is read: the author's access can't be read", err)
		return knowledgeResult{note: knowledgeNoteAccess}
	}
	if access < forge.AccessWrite {
		return knowledgeResult{note: knowledgeNoteNoAccess}
	}
	docs := slices.Clone(d.e.Knowledge.Read(ctx, plan)) // its rows are changed below
	// The file goes to the Job and the model, and a heading of it is a name
	// that was cut, so the rows are cleaned before it is built. d.secrets can
	// be read in this goroutine: all writes to it come before the goroutine
	// starts, and the dispatch returns once it has started it.
	rows := make([]knowledge.Row, len(docs))
	for i, doc := range docs {
		rows[i] = doc.Row
	}
	for i, row := range d.redactRows(rows) {
		docs[i].Row = row
	}
	return knowledgeResult{file: knowledge.File(docs), rows: plan.Rows()}
}

// redactRows is a copy of rows without the secrets of the run and the LLM keys
// (knowledge.Redact).
func (d *dispatcher) redactRows(rows []knowledge.Row) []knowledge.Row {
	return knowledge.Redact(rows, func(s string) string { return d.redact(d.e.redact(s)) })
}

// recordKnowledge stores what the run read, before its Job starts. When that
// fails the Job must not have the docs: the review would not say that it read
// them.
func (d *dispatcher) recordKnowledge(ctx context.Context, result knowledgeResult) bool {
	// A copy without keys: the store and the review's page get no key that a
	// link holds. The tools got the link as it is.
	rows := d.redactRows(result.rows)
	if err := d.e.Store.SetRunKnowledge(ctx, d.run.ID, rows, result.note, nil); err != nil {
		d.warnKnowledge("reviewing without the linked docs: what was read can't be stored", err)
		return false
	}
	return true
}

// clearKnowledge takes back what an earlier dispatch of the run recorded: the
// Job of this one gets no docs, and the page and the comment must not say that it
// read them. It can't clear the rows of a Job that runs with its docs: a run
// whose Job was recorded is not queued again for a review, and only a queued run
// is claimed. The claim says if there is something to clear, so a review with
// nothing to read costs no query. A reviewer never writes to its run.
func (d *dispatcher) clearKnowledge(ctx context.Context) {
	if d.isMember() || !d.run.KnowledgeRecorded {
		return
	}
	if err := d.e.Store.SetRunKnowledge(ctx, d.run.ID, nil, "", nil); err != nil {
		d.warnKnowledge("reviewing without the linked docs: what an earlier dispatch recorded of them can't be cleared", err)
	}
}

// dropKnowledge notes that the inputs of the Job had no room for the docs. When
// it is the run's, its reviewers get none either, also when their own inputs
// have the room: they read some of these again, and the page says dropped. A
// reviewer notes nothing, because the others may have the room.
func (d *dispatcher) dropKnowledge(ctx context.Context) {
	d.log.Warn(knowledgeDroppedMsg)
	if d.keepsRun() {
		return
	}
	d.e.knowledgeReads.dropped(d.reviewID())
	if err := d.e.Store.DropRunKnowledge(ctx, d.run.ID); err != nil {
		d.warnKnowledge("couldn't record that the linked docs were left out", err)
	}
}

func (d *dispatcher) warnKnowledge(msg string, err error) {
	d.log.Warn(msg, "error", d.redact(d.e.redact(err.Error())))
}

// knowledgePanicked logs a panic without its value, which can hold text of a doc
// or of a server. Call it in the deferred function, for the stack.
func (d *dispatcher) knowledgePanicked() {
	d.log.Error("reading the linked docs panicked", "stack", d.redact(d.e.redact(string(debug.Stack()))))
}
