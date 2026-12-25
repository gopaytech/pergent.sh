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
	"github.com/gopaytech/pergent.sh/internal/toolcall"
)

// The knowledge base: a review gets the docs that its change refers to. The
// model of the review looks them up. When nothing that it would read has changed
// since the last lookup, pergent.sh reads the same docs again and asks nobody.
// Both can take 2 minutes, and one loop starts every review, so the review goes
// back to the queue, a goroutine looks up and reads, and the next dispatch takes
// what it left in memory. The docs are extra: nothing here fails a review or holds
// it longer than the limit.

// KnowledgeLookup finds the docs that a change refers to (knowledge.Lookup).
type KnowledgeLookup interface {
	Ask(ctx context.Context, t knowledge.Text, o knowledge.Offered, m toolcall.Target, teamEntry bool) knowledge.Outcome
	Repeat(ctx context.Context, docs []knowledge.Row, o knowledge.Offered) knowledge.Outcome
}

const (
	// knowledgeReadLimit is the time for the checks and the lookup together.
	knowledgeReadLimit = 120 * time.Second
	// knowledgeGrace is how much longer a review waits: after its limit a lookup
	// closes its sessions, in 2 seconds at most, and then stores its tokens, in
	// knowledgeTokensLimit at most.
	knowledgeGrace = 8 * time.Second
	// knowledgeTokensLimit is the time to store the tokens of a lookup.
	knowledgeTokensLimit = 5 * time.Second
	// knowledgeKeep is how long what a lookup left stays in memory, for the later
	// attempts, the backup models and the reviewers of the same review.
	knowledgeKeep = time.Hour
)

// The notes of a review that asked no model. knowledge.NotePublic,
// knowledge.ErrTooManyTools and config.KnowledgeBaseImageNote are 3 more. The
// notes of a lookup are in package knowledge.
const (
	knowledgeNoteVisibility = "No doc was read: could not check the repository's visibility"
	knowledgeNoteNoAccess   = "No doc was read: the author has no write access"
	knowledgeNoteAccess     = "No doc was read: could not check the author's access"
)

// knowledgeDroppedMsg is logged when the inputs have no room for
// knowledge-base.md.
const knowledgeDroppedMsg = "reviewing without the docs of the knowledge base: the inputs are too large for them"

// knowledgeResult is what a review gets: the file, nil without a doc, and what
// its run records. The file holds the text of the docs, so it stays in memory.
type knowledgeResult struct {
	file []byte
	rows []knowledge.Row
	note string
	// lookup is nil when none was made. With one there are always rows or a
	// note: a later dispatch of the run clears the three only when it sees one
	// of these (Run.KnowledgeRecorded).
	lookup *store.LookupRecord
}

// knowledgeReads holds the lookups of the reviews, by the ID of a review's first
// run. The engine loop starts and takes them; a goroutine only finishes its own.
type knowledgeReads struct {
	mu       sync.Mutex
	byReview map[string]*knowledgeRead
	// running counts the goroutines, for EndTerm.
	running sync.WaitGroup
}

// knowledgeRead is one lookup. knowledgeReads.mu guards its fields.
type knowledgeRead struct {
	// key is the knowledge.Offered.Key of the lookup, and cancel ends it.
	key    string
	cancel context.CancelFunc
	// teamEntry says that it asks the model of a team's entry. A repeat asks none.
	teamEntry bool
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

// take returns the lookup of review for id, which no longer waits for it. It is
// nil without one. One that is not done at its deadline ends here with a
// note, for every attempt and reviewer alike: what its goroutine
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
	late := knowledgeResult{note: knowledge.NoteLimit, lookup: &store.LookupRecord{Key: r.key, At: now}}
	if r.teamEntry {
		// Nobody knows yet if a model answered, so only admins read more, and see
		// the tokens that come later (knowledge.Outcome.Admin).
		late.note, late.lookup.AdminNote = knowledge.NoteNoAnswer, knowledge.NoteLimit
	}
	r.end(late, now)
	return r, time.Time{}
}

// add notes the lookup of review with this key. cancel ends it.
func (k *knowledgeReads) add(review, key string, teamEntry bool, deadline time.Time, cancel context.CancelFunc) *knowledgeRead {
	k.mu.Lock()
	defer k.mu.Unlock()
	r := &knowledgeRead{key: key, cancel: cancel, teamEntry: teamEntry, deadline: deadline, waiting: map[string]string{}}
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

// waitedFor returns the runs that wait for a lookup that is not done.
func (k *knowledgeReads) waitedFor() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	var runs []string
	for _, r := range k.byReview {
		if !r.done {
			runs = slices.AppendSeq(runs, maps.Values(r.waiting))
		}
	}
	return runs
}

// cancelFor ends the lookups that one of runs waits for. The runs and reviewers
// that wait for one lookup are of one review, so nobody else needs it.
func (k *knowledgeReads) cancelFor(runs []string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, r := range k.byReview {
		for _, run := range r.waiting {
			if slices.Contains(runs, run) {
				r.cancel()
			}
		}
	}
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
// and forgets old lookups. It also ends the lookups of the reviews that are over,
// as after a newer push: they use tokens and hold a slot for nobody. It is the
// first step of a pass, so the dispatch after it starts them. What the store
// refuses stays for the next pass, and a review is due at its deadline anyway.
func (e *Engine) releaseKnowledge(ctx context.Context) error {
	var errs []error
	if waiting := e.knowledgeReads.waitedFor(); len(waiting) > 0 {
		over, err := e.Store.EndedRuns(ctx, waiting)
		if err != nil {
			errs = append(errs, fmt.Errorf("find the reviews that need no docs any more: %w", err))
		}
		e.knowledgeReads.cancelFor(over)
	}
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

// knowledgeLine is the line of the comment about the docs that run read,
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
		log.Warn("couldn't read which docs the review read", "error", e.redact(err.Error()))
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

// knowledge returns the docs that mr refers to, as knowledge-base.md, nil
// without one. With waiting the run, or in stageMember the reviewer, went back to
// the queue until they are read. What the review read, or why it read nothing, is
// stored on the run. A trouble with the docs is only logged; err is the store's
// when the run could not be put back, which WatchOnce does later.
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

	// Nothing is in memory: this is the first dispatch of the review, or its lookup
	// was before a restart or an hour ago. A later attempt and a reviewer are of a
	// review that made its lookup, so they never ask the model: they could get
	// other docs than those that the review's page names.
	var earlier *earlierLookup
	if d.isMember() || d.run.AttemptOf != nil {
		var left knowledgeResult
		if earlier, left = d.reviewLookup(ctx); earlier == nil {
			d.keepKnowledge(ctx, left)
			return nil, false, nil
		}
	}

	q, note := d.planKnowledge(ctx, repo, mr)
	switch {
	case q == nil && d.isMember():
		return nil, false, nil
	case q == nil && note == "":
		d.clearKnowledge(ctx)
		return nil, false, nil
	case q == nil:
		d.recordKnowledge(ctx, knowledgeResult{note: note})
		return nil, false, nil
	}
	if earlier == nil {
		docs, repeat, err := d.lookupMode(ctx, q.key)
		if err != nil {
			d.warnKnowledge("asking the model: the last lookup can't be read", err)
		} else if repeat {
			earlier = &earlierLookup{key: q.key, docs: docs}
		}
	}
	asksTeam := d.teamEntry()
	if earlier != nil {
		q.key, q.earlier, asksTeam = earlier.key, earlier, false
	}

	limit := e.knowledgeLimit
	if limit == 0 {
		limit = knowledgeReadLimit
	}
	deadline := e.now().Add(limit + knowledgeGrace)
	if err := d.postpone(ctx, deadline); err != nil {
		return nil, false, err
	}
	lctx, cancel := context.WithTimeout(ctx, limit)
	read = reads.add(review, q.key, asksTeam, deadline, cancel)
	reads.wait(read, id, release)
	d.startKnowledge(lctx, read, plat, mr, q)
	return nil, true, nil
}

// startKnowledge looks up the docs in a goroutine, which ends with ctx, and then
// wakes the loop.
func (d *dispatcher) startKnowledge(ctx context.Context, read *knowledgeRead, plat Platform, mr forge.Change, q *knowledgeQuestion) {
	reads := &d.e.knowledgeReads
	reads.running.Add(1)
	go func() {
		defer reads.running.Done()
		defer read.cancel()
		reads.finish(read, d.findKnowledge(ctx, plat, mr, q), d.e.now())
		d.e.Wake()
	}()
}

// knowledgeQuestion is what a lookup starts from. It holds the header values of
// the sources, so never log one.
type knowledgeQuestion struct {
	text    knowledge.Text
	offered knowledge.Offered
	// key is offered.Key(text), or the key of earlier.
	key string
	// earlier is the lookup to repeat. Nil asks the model.
	earlier *earlierLookup
}

// earlierLookup is a lookup that is made again, with no model. docs are the
// calls whose answers the review got, which can be none, and key is its key.
type earlierLookup struct {
	key  string
	docs []knowledge.Row
	// partly says that docs are not all that the lookup handed over, or that it
	// did not end. The next push then asks the model.
	partly bool
}

// lookupMode says how the first attempt of a review gets its docs: repeat reads
// docs again, which can be none, and else the model is asked. The last lookup of
// the merge request decides. It can be repeated when it ended, had the same key
// and lost no argument of a doc. A lookup that this run recorded before a restart
// is the last one, also when a person asked for the review: it was made for that.
// Any other lookup is not repeated for a person.
func (d *dispatcher) lookupMode(ctx context.Context, key string) (docs []knowledge.Row, repeat bool, err error) {
	st := d.e.Store
	var rows []knowledge.Row
	last, found, err := st.RunLookup(ctx, d.run.ID)
	switch {
	case err != nil:
		return nil, false, err
	case found:
		rows, _, err = st.RunKnowledge(ctx, d.run.ID)
	case d.askedFor():
		return nil, false, nil
	default:
		last, rows, found, err = st.LastLookup(ctx, d.run.ID)
	}
	if err != nil || !found || !last.Ended || last.Key != key {
		return nil, false, err
	}
	if docs, repeat = knowledge.Repeatable(rows); !repeat {
		return nil, false, nil
	}
	return docs, true, nil
}

// reviewLookup is the lookup that a later attempt or a reviewer repeats: that of
// the review's first run, or of the reviewer's run. A doc that was dropped for its
// size is left out, and so is one that can't be read again. Without a doc earlier
// is nil, and left is what the review has. A trouble with the store gives neither.
func (d *dispatcher) reviewLookup(ctx context.Context) (earlier *earlierLookup, left knowledgeResult) {
	from := d.reviewID()
	if d.isMember() {
		from = d.run.ID
	}
	rows, note, err := d.e.Store.RunKnowledge(ctx, from)
	var rec store.LookupRecord
	var found bool
	if err == nil {
		rec, found, err = d.e.Store.RunLookup(ctx, from)
	}
	if err != nil {
		d.warnKnowledge("reviewing without docs: what the review read before can't be read", err)
		return nil, knowledgeResult{}
	}
	isRead := func(r knowledge.Row) bool { return r.Result == knowledge.ResultRead }
	docs, whole := knowledge.Repeatable(rows)
	docs = slices.DeleteFunc(docs, func(r knowledge.Row) bool { return !isRead(r) })
	if len(docs) > 0 {
		return &earlierLookup{key: rec.Key, docs: docs, partly: !whole || !rec.Ended}, knowledgeResult{}
	}
	left.note = note
	if slices.ContainsFunc(rows, isRead) {
		// The review read these, and this attempt can't.
		left.note, rec.Ended = knowledge.NoteNoDoc, false
	}
	left.rows = slices.DeleteFunc(rows, isRead)
	if found {
		left.lookup = &rec
	}
	return nil, left
}

// keepKnowledge records what the review of a later attempt has when no doc of it
// is read again, as an attempt does that finds the lookup in memory. A reviewer
// never writes to its run.
func (d *dispatcher) keepKnowledge(ctx context.Context, left knowledgeResult) {
	switch {
	case d.isMember():
	case len(left.rows) == 0 && left.note == "":
		d.clearKnowledge(ctx)
	default:
		d.recordKnowledge(ctx, left)
	}
}

// planKnowledge works out what the lookup of mr may call. q is nil when there is
// nothing to look up: no team owns the repository, it has no tool that is on, or
// after an error, which is logged. note says why in the cases that people should
// know about. The text of the change is from anyone, and a panic must not stop
// the loop that starts every review.
func (d *dispatcher) planKnowledge(ctx context.Context, repo settings.Effective, mr forge.Change) (q *knowledgeQuestion, note string) {
	defer func() {
		if recover() != nil {
			d.knowledgePanicked()
			q, note = nil, knowledge.NoteInternal
		}
	}()
	st := d.e.Store
	team, owned, err := st.OwnerTeam(ctx, repo.Instance, repo.Project)
	if err != nil {
		d.warnKnowledge("reviewing without docs: the owner team can't be read", err)
		return nil, ""
	}
	if !owned {
		return nil, ""
	}
	stored, err := st.KnowledgeSourcesFor(ctx, team)
	if err != nil {
		d.warnKnowledge("reviewing without docs: the knowledge sources can't be read", err)
		return nil, ""
	}
	if len(stored) == 0 {
		return nil, ""
	}
	off, err := st.KnowledgeOff(ctx, repo.Instance, repo.Project)
	if err != nil {
		d.warnKnowledge("reviewing without docs: what the repository switched off can't be read", err)
		return nil, ""
	}
	sources := make([]knowledge.Source, len(stored))
	for i, k := range stored {
		sources[i] = k.Open(d.e.Box.Open)
	}
	offered, err := knowledge.NewOffered(sources, off)
	if err != nil { // only ErrTooManyTools, whose text is the note
		return nil, err.Error()
	}
	if offered.Empty() {
		return nil, ""
	}
	if note := config.KnowledgeBaseImageNote(d.e.Config.Jobs.Image); note != "" {
		return nil, note
	}
	text := knowledge.Text{Title: mr.Title, Description: mr.Description, Branch: mr.SourceBranch}
	return &knowledgeQuestion{text: text, offered: offered, key: offered.Key(text)}, ""
}

// findKnowledge checks that the docs may be read, looks them up and stores the
// tokens of that, also when ctx ended. It runs in its own goroutine and writes
// nothing else to the database. A panic gives a note: the review waits for this
// result.
func (d *dispatcher) findKnowledge(ctx context.Context, plat Platform, mr forge.Change, q *knowledgeQuestion) (result knowledgeResult) {
	record := func() *store.LookupRecord { return &store.LookupRecord{Key: q.key, At: d.e.now()} }
	defer func() {
		if recover() != nil {
			d.knowledgePanicked()
			result = knowledgeResult{note: knowledge.NoteInternal, lookup: record()}
		}
	}()
	if note := d.knowledgeRefused(ctx, plat, mr); note != "" {
		return knowledgeResult{note: note}
	}
	out := d.lookUp(ctx, q)
	if out.Asked {
		d.storeLookupTokens(ctx, out.Usage)
	}
	lookup := record()
	lookup.Ended, lookup.AdminNote = out.Ended, out.Admin
	return knowledgeResult{file: knowledge.File(out.Docs), rows: out.Rows, note: out.Note, lookup: lookup}
}

// teamEntry says that the run was about to start on the entry of a team.
func (d *dispatcher) teamEntry() bool { return d.entry.Ref.Source == store.SourceTeam }

// lookUp makes the lookup. It repeats the earlier one of q, or asks the model of
// the entry that the run was about to start on, with the same address and key as
// the Job.
//
// d can be read in this goroutine: all writes to it come before the goroutine
// starts, and the dispatch returns once it has started it.
func (d *dispatcher) lookUp(ctx context.Context, q *knowledgeQuestion) knowledge.Outcome {
	// The secrets of the run go before an answer reaches the model.
	l := d.e.Knowledge(d.hideSecrets)
	if earlier := q.earlier; earlier != nil {
		if len(earlier.docs) == 0 {
			return knowledge.Outcome{Note: knowledge.NoteNothing, Ended: true}
		}
		out := l.Repeat(ctx, earlier.docs, q.offered)
		if out.Ended && earlier.partly {
			out.Ended, out.Note = false, ""
		}
		return out
	}
	entry := d.entry.Entry
	model := toolcall.Target{Provider: entry.LLM.Provider, Model: entry.LLM.Model, BaseURL: entry.LLM.BaseURL,
		Key: entry.Key, MaxOutput: int(entry.LLM.MaxOutput)}
	return l.Ask(ctx, q.text, q.offered, model, d.teamEntry())
}

// storeLookupTokens stores what a lookup used, on the entry it used: the review
// can end up on another one. ctx can have ended, by a newer push or a stop, and
// the tokens count all the same. A pod that lost the lease can't store them: the
// store refuses that at once.
func (d *dispatcher) storeLookupTokens(ctx context.Context, used toolcall.Usage) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), knowledgeTokensLimit)
	defer cancel()
	entry := d.entry.Entry
	if err := d.e.Store.AddLookupUsage(ctx, store.LookupUsage{
		RunID: d.run.ID, MR: d.run.MR, ProjectPath: d.run.ProjectPath,
		Entry: d.entry.Ref, Provider: entry.LLM.Provider, Model: entry.LLM.Model, EntryTeam: entry.TeamID,
		At: d.e.now(), Usage: used,
	}); err != nil {
		d.warnKnowledge("the tokens of a lookup can't be stored, so no quota or limit counts them", err)
	}
}

// knowledgeRefused says why the review may read no doc: the repository is
// public, or the author of the change can't write to it. It is "" when it may.
func (d *dispatcher) knowledgeRefused(ctx context.Context, plat Platform, mr forge.Change) (note string) {
	vis, err := plat.Forge.Visibility(ctx, d.run.ProjectPath)
	if err != nil {
		d.warnKnowledge("no doc is read: the repository's visibility can't be read", err)
		return knowledgeNoteVisibility
	}
	switch vis {
	case forge.VisPrivate, forge.VisInternal:
	case forge.VisPublic:
		return knowledge.NotePublic
	default:
		return knowledgeNoteVisibility
	}
	if mr.AuthorID == 0 {
		// The account is gone (authorTrust).
		return knowledgeNoteNoAccess
	}
	access, err := plat.Forge.AccessLevel(ctx, d.run.MR.ProjectID, mr.Author, mr.AuthorID)
	if err != nil {
		d.warnKnowledge("no doc is read: the author's access can't be read", err)
		return knowledgeNoteAccess
	}
	if access < forge.AccessWrite {
		return knowledgeNoteNoAccess
	}
	return ""
}

// hideSecrets removes the secrets of the run and the LLM keys from text.
func (d *dispatcher) hideSecrets(text string) string { return d.redact(d.e.redact(text)) }

// recordKnowledge stores what the run read, before its Job starts. When that
// fails the Job must not have the docs: the review would not say that it read
// them. The attempts of a review that share a lookup each store it.
func (d *dispatcher) recordKnowledge(ctx context.Context, result knowledgeResult) bool {
	// The lookup removed the secrets that its run knew. This one can know more.
	rows, lookup := knowledge.Redact(result.rows, d.hideSecrets), result.lookup
	if lookup != nil {
		clean := *lookup
		clean.AdminNote = d.hideSecrets(clean.AdminNote)
		lookup = &clean
	}
	if err := d.e.Store.SetRunKnowledge(ctx, d.run.ID, rows, result.note, lookup); err != nil {
		d.warnKnowledge("reviewing without docs: what was read can't be stored", err)
		return false
	}
	return true
}

// clearKnowledge takes back what an earlier dispatch of the run recorded: the
// Job of this one gets no docs, and the page and the comment must not say that it
// read them. It can't clear the rows of a Job that runs with its docs: a run
// whose Job was recorded is not queued again for a review, and only a queued run
// is claimed. The claim says if there is something to clear, so a review with
// nothing to look up writes nothing. Not for a reviewer: it never writes to its
// run.
func (d *dispatcher) clearKnowledge(ctx context.Context) {
	if !d.run.KnowledgeRecorded {
		return
	}
	if err := d.e.Store.SetRunKnowledge(ctx, d.run.ID, nil, "", nil); err != nil {
		d.warnKnowledge("reviewing without docs: what an earlier dispatch recorded of them can't be cleared", err)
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
		d.warnKnowledge("couldn't record that the docs were left out", err)
	}
}

func (d *dispatcher) warnKnowledge(msg string, err error) {
	d.log.Warn(msg, "error", d.hideSecrets(err.Error()))
}

// knowledgePanicked logs a panic without its value, which can hold text of a doc
// or of a server. Call it in the deferred function, for the stack.
func (d *dispatcher) knowledgePanicked() {
	d.log.Error("looking up the docs panicked", "stack", d.hideSecrets(string(debug.Stack())))
}
