package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gopaytech/pergent/graph"

	"github.com/gopaytech/pergent.sh/internal/codegraph"
	"github.com/gopaytech/pergent.sh/internal/github"
	"github.com/gopaytech/pergent.sh/internal/gitlab"
	"github.com/gopaytech/pergent.sh/internal/kube"
	"github.com/gopaytech/pergent.sh/internal/lease"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// The code graph (docs/concepts/code-graph.md). It is off unless the install
// has graph storage (GraphsOn) and a repository's Code graph switch is on;
// with the switch off nothing here runs for that repository, and dispatch
// builds the Job of before. A review of a repository with the switch on asks
// for a head check (WantGraph), which never blocks it. The graph loop
// (RunGraphs), in its own goroutine, reads the default branch head at most
// every graphCheckGap, queues a build when the stored graph is of another
// commit or its file is gone, and runs one build Job at a time. The Job posts
// the graph (CompleteGraph), which is checked, encoded again and kept on the
// graphs volume, newest only. A review of a change into that branch downloads
// it (RunGraph) into its Job.
//
// Any pod can get the post, and all pods write on the same volume. A lock in
// Postgres (store.LockGraph) orders writing the file of a repository against
// deleting it.

const (
	// graphCheckGap is the least time between two reads of a repository's
	// default branch head.
	graphCheckGap = 10 * time.Minute
	// graphCap is how many build Jobs run at once in the install.
	graphCap = 1
	// graphPodBudget bounds what the pod does before the Job: reading the
	// clone target and creating the Job.
	graphPodBudget = time.Minute
	// graphGrace is how much longer than the Job's deadline its post is
	// waited for.
	graphGrace = time.Minute
	// graphWantQueue is how many head checks can wait; one more is dropped,
	// and the next review asks again.
	graphWantQueue = 256
	// graphLockWait is how long a pod waits for the lock of a graph file,
	// with the connect.
	graphLockWait = 10 * time.Second
	// graphSweepLockWait is graphLockWait for a sweep, and graphSweepBudget
	// is when a sweep starts no more drops. The graph loop waits for the
	// sweep, and the next one goes on with what is left.
	graphSweepLockWait = 3 * time.Second
	graphSweepBudget   = 15 * time.Second
)

// errGraphInstance is the error of a switch that this pod can't judge.
var errGraphInstance = errors.New("this pod does not know the repository's instance yet")

// errGraphLockLost is the error of a graph file that was not written because
// the lock was gone.
var errGraphLockLost = errors.New("the lock of the graph file is gone")

var (
	// graphPassInterval is how often queued builds are looked for without a
	// wake-up, graphSweepInterval how often expired builds are failed.
	graphPassInterval  = 10 * time.Second
	graphSweepInterval = time.Minute
)

// GraphsOn reports whether this install can build and keep code graphs: the
// chart set the graphs volume and the graph image, and pergent.sh's own image
// is known (the build posts with it, and a review downloads with it).
func (e *Engine) GraphsOn() bool {
	return e.GraphDir != "" && e.GraphImage != "" && e.ScanImage != "" && e.Launcher != nil
}

// graphPath is the file of instance's repository project: the SHA-256 of the
// instance and the lower-cased path, so no name from a platform is a path.
// store.LockGraph makes the path lower case in the same way, so all spellings
// of a file have one lock.
func (e *Engine) graphPath(instance, project string) string {
	h := sha256.Sum256([]byte(instance + "\x00" + strings.ToLower(project)))
	return filepath.Join(e.GraphDir, hex.EncodeToString(h[:])+".json")
}

// graphFileMissing reports whether the file of instance's repository project is
// not there. Any other error of the volume is logged, and is not a missing file:
// a volume that fails for a moment must not build every graph again.
func (e *Engine) graphFileMissing(instance, project string) bool {
	_, err := os.Stat(e.graphPath(instance, project))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		e.log().Info("code graph: couldn't look for the graph file", "instance", instance, "project", project,
			"error", err.Error())
	}
	return errors.Is(err, os.ErrNotExist)
}

func (e *Engine) graphWantCh() chan RepoKey {
	e.graphOnce.Do(func() { e.graphWant = make(chan RepoKey, graphWantQueue) })
	return e.graphWant
}

// WantGraph asks the graph loop for a head check of instance's repository
// project. It never blocks: with the queue full the ask is dropped.
func (e *Engine) WantGraph(instance, project string) {
	if !e.GraphsOn() {
		return
	}
	select {
	case e.graphWantCh() <- RepoKey{Instance: instance, Project: project}:
	default:
	}
}

// RunGraphs runs the graph loop until ctx is done. Without GraphsOn it
// returns at once.
func (e *Engine) RunGraphs(ctx context.Context) {
	if !e.GraphsOn() {
		return
	}
	e.sweepGraphs(ctx)
	e.launchGraphs(ctx)
	pass := time.NewTicker(graphPassInterval)
	defer pass.Stop()
	sweep := time.NewTicker(graphSweepInterval)
	defer sweep.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case k := <-e.graphWantCh():
			e.checkGraphHead(ctx, k.Instance, k.Project)
			e.launchGraphs(ctx)
		case <-pass.C:
			e.launchGraphs(ctx)
		case <-sweep.C:
			e.sweepGraphs(ctx)
			e.launchGraphs(ctx)
		}
	}
}

// graphOn reports whether instance's repository project has its Code graph
// switch on, paused or not (a paused repository keeps its graph), and whether
// it is paused. A repository that is gone, or comes from the config file, is
// off. A switch that is on, for an instance that this pod has not heard of yet,
// is an error: "off" would delete its graph.
func (e *Engine) graphOn(ctx context.Context, instance, project string) (on, paused bool, err error) {
	eff, ok, err := e.settings().GetAny(ctx, instance, project)
	if err != nil {
		return false, false, err
	}
	if ok {
		return eff.GraphContext, eff.Paused, nil
	}
	// The settings say the same for a repository that is gone and for one of
	// an instance that is not in this pod's registry.
	row, found, err := e.Store.AnyDashboardRepo(ctx, instance, project)
	if err != nil {
		return false, false, err
	}
	if found && row.GraphContext {
		return false, false, errGraphInstance
	}
	return false, false, nil
}

// checkGraphHead reads the default branch head of a repository with the
// switch on, at most every graphCheckGap, and queues a build when the stored
// graph is of another commit, there is none, or its file is gone (an install
// that moves to another volume starts with an empty one). A failure is logged;
// the next check after the gap tries again.
func (e *Engine) checkGraphHead(ctx context.Context, instance, project string) {
	log := e.log().With("instance", instance, "project", project)
	if on, paused, err := e.graphOn(ctx, instance, project); err != nil || !on || paused {
		if err != nil {
			log.Info("code graph: couldn't read the repository's settings", "error", e.redact(err.Error()))
		}
		return
	}
	due, err := e.Store.TakeGraphCheck(ctx, instance, project, e.now(), graphCheckGap)
	if err != nil || !due {
		if err != nil {
			log.Info("code graph: couldn't record the head check", "error", e.redact(err.Error()))
		}
		return
	}
	t, err := e.graphTarget(ctx, instance, project, false)
	if err != nil {
		log.Info("code graph: couldn't read the default branch", "reason", err.Error())
		return
	}
	g, _, err := e.Store.RepoGraph(ctx, instance, project)
	if err != nil {
		log.Info("code graph: couldn't read the stored graph", "error", e.redact(err.Error()))
		return
	}
	if g.Commit == t.Commit && g.Branch == t.Branch && !e.graphFileMissing(instance, project) {
		return
	}
	queued, err := e.Store.QueueGraphBuild(ctx, instance, project, t.Branch, t.Commit, e.now())
	if err != nil {
		log.Info("code graph: couldn't queue the build", "error", e.redact(err.Error()))
		return
	}
	if queued {
		log.Info("code graph: build queued", "branch", t.Branch, "commit", t.Commit)
	}
}

// graphLog starts the code graph's log lines.
const graphLog = "code graph: "

// graphTarget is the default branch of instance's repository project, its
// head, and where the Job clones it. With token it also holds the read-only
// clone token (dispatch's: the GitLab deploy token, or a GitHub token for
// this one repository), which goes to the clone container only. The error is
// one of readiness's reasons; what the platform answered is logged.
func (e *Engine) graphTarget(ctx context.Context, instance, project string, token bool) (scanTarget, error) {
	log := e.log().With("instance", instance, "project", project)
	p, found, err := e.Store.ProjectByPath(ctx, instance, project)
	switch {
	case err != nil:
		log.Info("code graph: couldn't load the project", "error", e.redact(err.Error()))
		return scanTarget{}, errDefaultBranch
	case !found:
		return scanTarget{}, errNotSetUp
	}
	plat, ok := e.Platforms.Get(instance)
	switch {
	case ok && plat.isGitHub() && plat.GitHub != nil && plat.GitHub.App != nil:
		return e.gitHubGraphTarget(ctx, plat.GitHub.App, p, token)
	case ok && !plat.isGitHub() && plat.GitLab != nil:
		return e.gitLabGraphTarget(ctx, plat.GitLab, p, token)
	}
	return scanTarget{}, errDefaultBranch
}

func (e *Engine) gitLabGraphTarget(ctx context.Context, gl *gitlab.Client, p store.Project, token bool) (scanTarget, error) {
	log := e.log().With("instance", p.Instance, "project", p.Path, "project_id", p.ProjectID)
	t := scanTarget{RepoURL: p.HTTPURLToRepo, GitUser: p.DeployTokenUsername}
	gp, commit, err := e.gitLabHead(ctx, log, graphLog, gl, p)
	if err != nil {
		return t, err
	}
	t.Branch, t.Commit = gp.DefaultBranch, commit
	if !token {
		return t, nil
	}
	t.GitToken, err = e.gitLabCloneToken(log, graphLog, p)
	return t, err
}

func (e *Engine) gitHubGraphTarget(ctx context.Context, app *github.App, p store.Project, token bool) (scanTarget, error) {
	log := e.log().With("instance", p.Instance, "project", p.Path, "project_id", p.ProjectID)
	t := scanTarget{RepoURL: p.HTTPURLToRepo, GitUser: gitHubCloneUser}
	if p.InstallationID == 0 {
		return t, errNotSetUp
	}
	owner, name, _ := strings.Cut(p.Path, "/")
	defaultBranch, branch, err := e.gitHubHead(ctx, log, graphLog, app.Client(p.InstallationID), owner, name)
	if err != nil {
		return t, err
	}
	t.Branch, t.Commit = defaultBranch, branch.Commit
	if !token {
		return t, nil
	}
	t.GitToken, err = e.gitHubCloneToken(ctx, log, graphLog, app, p)
	return t, err
}

// launchGraphs claims queued builds and starts them while fewer than
// graphCap run.
func (e *Engine) launchGraphs(ctx context.Context) {
	for ctx.Err() == nil {
		g, ok, err := e.Store.ClaimGraphBuild(ctx, graphCap, e.now().Add(graphPodBudget+graphGrace))
		if err != nil {
			if ctx.Err() == nil {
				e.log().Error("code graph: claiming a build failed", "error", e.redact(err.Error()))
			}
			return
		}
		if !ok {
			return
		}
		e.startGraph(ctx, g)
	}
}

// startGraph starts a claimed build's Job: the switch is checked again (a
// repository switched off meanwhile is dropped, not built), the clone target
// read, then the Job's name, token hash and deadline stored, then the Job
// created (a fast Job never posts before its token is known). Any stop fails
// the build.
func (e *Engine) startGraph(ctx context.Context, g store.RepoGraph) {
	log := e.log().With("build", g.BuildID, "instance", g.Instance, "project", g.Project)
	on, paused, err := e.graphOn(ctx, g.Instance, g.Project)
	switch {
	case err != nil:
		log.Error("code graph: couldn't read the repository's settings", "error", e.redact(err.Error()))
		e.failGraph(ctx, g.BuildID, codegraph.MsgTarget)
		return
	case !on:
		e.DropGraph(ctx, g.Instance, g.Project)
		return
	case paused:
		// Its graph stays; the next head check after the resume builds.
		e.failGraph(ctx, g.BuildID, codegraph.MsgPaused)
		return
	}
	pctx, cancel := context.WithTimeout(ctx, graphPodBudget)
	defer cancel()
	t, err := e.graphTarget(pctx, g.Instance, g.Project, true)
	defer clear(t.GitToken)
	if err != nil {
		log.Info("code graph: stopped before the Job", "reason", err.Error())
		e.failGraph(ctx, g.BuildID, codegraph.MsgTarget)
		return
	}
	token, hash, err := mintToken()
	if err != nil {
		log.Error("code graph: minting the token failed", "error", err.Error())
		e.failGraph(ctx, g.BuildID, codegraph.MsgStart)
		return
	}
	name := kube.GraphJobName(g.BuildID)
	err = e.Store.StartGraphJob(ctx, g.BuildID, name, hash, e.now().Add(kube.GraphJobTimeout+graphGrace))
	switch {
	case errors.Is(err, store.ErrGraphBuildNotFound):
		log.Info("code graph: the build was gone before its Job started")
		return
	case err != nil:
		log.Error("code graph: recording the Job failed", "error", e.redact(err.Error()))
		e.failGraph(ctx, g.BuildID, codegraph.MsgStart)
		return
	}
	p := kube.GraphJobParams{
		Name: name, BuildID: g.BuildID,
		GitImage: e.Config.Jobs.Image, GraphImage: e.GraphImage, Image: e.ScanImage,
		RepoURL: t.RepoURL, GitUsername: t.GitUser, Branch: g.BuildBranch, Commit: g.BuildCommit,
		ResultURL: strings.TrimRight(e.Config.CallbackURL, "/") + "/graphs/" + g.BuildID + "/result",
	}
	if err := e.Launcher.LaunchGraph(pctx, p, string(t.GitToken), token); err != nil {
		log.Error("code graph: starting the Job failed", "job", name, "error", e.redact(err.Error()))
		e.failGraph(ctx, g.BuildID, codegraph.MsgStart)
		return
	}
	log.Info("code graph: Job started", "job", name, "branch", g.BuildBranch, "commit", g.BuildCommit)
}

func (e *Engine) failGraph(ctx context.Context, id, reason string) {
	if _, err := e.Store.FailGraphBuild(ctx, id, reason, e.now()); err != nil {
		e.log().Error("code graph: recording a failed build failed", "build", id, "error", e.redact(err.Error()))
	}
}

// sweepGraphs fails the builds past their deadline, and deletes their Jobs. Then
// it drops the graphs that an earlier DropGraph left (sweepLeftoverGraphs).
func (e *Engine) sweepGraphs(ctx context.Context) {
	expired, err := e.Store.ExpiredGraphBuilds(ctx, e.now())
	if err != nil {
		if ctx.Err() == nil {
			e.log().Error("code graph: listing the expired builds failed", "error", e.redact(err.Error()))
		}
		return
	}
	for _, g := range expired {
		if g.BuildJob != "" && e.Launcher != nil {
			if err := e.Launcher.Delete(ctx, g.BuildJob); err != nil {
				e.log().Info("code graph: couldn't delete an expired build's Job", "job", g.BuildJob, "error", e.redact(err.Error()))
			}
		}
		e.log().Info("code graph: build timed out", "build", g.BuildID, "instance", g.Instance, "project", g.Project)
		e.failGraph(ctx, g.BuildID, codegraph.MsgTimedOut)
	}
	e.sweepLeftoverGraphs(ctx)
}

// sweepLeftoverGraphs drops the graphs whose switch is off: DropGraph can miss
// the lock or the database, and nobody calls it again for a repository that is
// gone. It stops when ctx ends or graphSweepBudget is over.
func (e *Engine) sweepLeftoverGraphs(ctx context.Context) {
	budget, cancel := context.WithTimeout(ctx, graphSweepBudget)
	defer cancel()
	left, err := e.Store.LeftoverGraphs(budget)
	if err != nil {
		if !termOver(ctx) {
			e.log().Error("code graph: listing the graphs with no switch failed", "error", e.redact(err.Error()))
		}
		return
	}
	for _, g := range left {
		if termOver(budget) {
			return
		}
		e.dropLeftoverGraph(budget, g.Instance, g.Project)
	}
}

// dropLeftoverGraph is DropGraph for a graph whose switch was off when it was
// listed. It reads the switch again under the lock, and keeps the graph when the
// switch is on by then or can't be read.
func (e *Engine) dropLeftoverGraph(ctx context.Context, instance, project string) {
	lock, ok := e.lockGraphToDrop(ctx, instance, project, graphSweepLockWait)
	if !ok {
		return
	}
	defer lock.Unlock()
	on, _, err := e.graphOn(ctx, instance, project)
	if err != nil {
		e.log().Info("code graph: couldn't read the repository's settings, so its graph stays", "instance", instance,
			"project", project, "error", e.redact(err.Error()))
		return
	}
	if !on {
		e.dropGraphLocked(ctx, instance, project, lock.Held)
	}
}

// CompleteGraph takes what a build Job posted with token: a graph, or a
// codegraph.ErrorBody. A token that is not the running build's is
// codegraph.Unauthorized and changes nothing. A graph that doesn't decode as
// pergent-graph/v1, or is of another commit, fails the build; an error is
// stored in pergent.sh's words (codegraph.Shown). A good graph is encoded
// again, written to its file (a temp file, then renamed), then recorded. All of
// these are codegraph.Stored: the Job has nothing to try again. An error leaves
// the build running, so the Job posts again: also when the lock of the file is
// not free in time, or is lost before the file is in its place.
func (e *Engine) CompleteGraph(ctx context.Context, id, token string, body []byte) (codegraph.Outcome, error) {
	hash := hashToken(token)
	g, ok, err := e.Store.GraphBuild(ctx, id, hash)
	if err != nil {
		return 0, err
	}
	if !ok {
		return codegraph.Unauthorized, nil
	}
	log := e.log().With("build", id, "instance", g.Instance, "project", g.Project)
	f, decodeErr := graph.Decode(bytes.NewReader(body))
	if decodeErr != nil {
		var eb codegraph.ErrorBody
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.DisallowUnknownFields()
		if dec.Decode(&eb) == nil && eb.Error != "" {
			log.Info("code graph: the build failed", "reason", codegraph.Shown(eb.Error))
			e.failGraph(ctx, id, codegraph.Shown(eb.Error))
			return codegraph.Stored, nil
		}
		log.Info("code graph: the build sent a graph that can't be used", "reason", decodeErr.Error())
		e.failGraph(ctx, id, codegraph.MsgUnusable)
		return codegraph.Stored, nil
	}
	if f.Commit != g.BuildCommit {
		e.failGraph(ctx, id, codegraph.MsgWrongHead)
		return codegraph.Stored, nil
	}
	out, err := f.Encode()
	if err != nil {
		log.Info("code graph: the graph can't be encoded", "reason", err.Error())
		e.failGraph(ctx, id, codegraph.MsgUnusable)
		return codegraph.Stored, nil
	}

	// Only now: a post without the token of a build opens no connection.
	lock, err := e.lockGraph(ctx, g.Instance, g.Project, graphLockWait)
	if err != nil {
		return 0, err
	}
	defer lock.Unlock()
	size := store.StoredGraph{SizeBytes: int64(len(out)), Nodes: len(f.Nodes), Edges: len(f.Edges)}
	return e.completeGraphLocked(ctx, id, hash, out, size, lock.Held)
}

// lockGraph waits for the lock of the graph file of instance's repository
// project, for wait at most.
func (e *Engine) lockGraph(ctx context.Context, instance, project string, wait time.Duration) (*store.GraphLock, error) {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	return e.Store.LockGraph(ctx, instance, project)
}

// completeGraphLocked stores the graph out of the build id, under the lock of
// its file. held returns an error when the lock is gone.
func (e *Engine) completeGraphLocked(ctx context.Context, id string, hash, out []byte, size store.StoredGraph,
	held func(context.Context) error) (codegraph.Outcome, error) {
	// The wait for the lock can be long. A build that ended meanwhile, or that
	// another one replaced, writes nothing: the file can be a newer one.
	g, ok, err := e.Store.GraphBuild(ctx, id, hash)
	if err != nil {
		return 0, err
	}
	if !ok {
		e.log().Info("code graph: the build ended before its graph was stored", "build", id)
		return codegraph.Stored, nil
	}
	log := e.log().With("build", id, "instance", g.Instance, "project", g.Project)
	// Switched off since the build started (or removed): DropGraph has
	// run, or will find nothing to delete; nothing is written. A paused
	// repository keeps its graph, so its build is stored.
	if on, _, err := e.graphOn(ctx, g.Instance, g.Project); err != nil {
		return 0, err
	} else if !on {
		e.dropGraphLocked(ctx, g.Instance, g.Project, held)
		return codegraph.Stored, nil
	}
	// The file goes first: a row that names a commit its file doesn't hold
	// would never be built again, a file newer than its row is rebuilt by
	// the next head check.
	err = writeGraphFile(e.graphPath(g.Instance, g.Project), out, func() error { return held(ctx) })
	if errors.Is(err, errGraphLockLost) {
		return 0, err
	}
	if err != nil {
		log.Error("code graph: writing the graph failed", "error", e.redact(err.Error()))
		e.failGraph(ctx, id, codegraph.MsgStore)
		return codegraph.Stored, nil
	}
	stored, err := e.Store.StoreGraph(ctx, id, hash, size, e.now())
	if err != nil {
		return 0, err
	}
	if stored {
		log.Info("code graph: stored", "commit", g.BuildCommit, "bytes", size.SizeBytes, "nodes", size.Nodes, "edges", size.Edges)
	}
	return codegraph.Stored, nil
}

// GraphTokenOK reports whether token is the running build id's. It spends
// nothing: the callback asks it before it reads the body, and CompleteGraph
// checks again.
func (e *Engine) GraphTokenOK(ctx context.Context, id, token string) (bool, error) {
	_, ok, err := e.Store.GraphBuild(ctx, id, hashToken(token))
	return ok, err
}

// GraphTooLarge fails the build whose Job posted a body over the limit, when
// token is the build's.
func (e *Engine) GraphTooLarge(ctx context.Context, id, token string) error {
	if _, ok, err := e.Store.GraphBuild(ctx, id, hashToken(token)); err != nil || !ok {
		return err
	}
	e.failGraph(ctx, id, codegraph.MsgTooLarge)
	return nil
}

// writeGraphFile writes b to path through a temp file in the same folder,
// so a reader sees the old file or the new one, whole. It calls held right
// before the rename: a pod that was stopped for minutes may have lost the lock,
// and must not replace a newer file. The error is then errGraphLockLost, and the
// old file stays.
func writeGraphFile(path string, b []byte, held func() error) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".graph-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, err = tmp.Write(b)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		if herr := held(); herr != nil {
			err = fmt.Errorf("%w: %w", errGraphLockLost, herr)
		}
	}
	if err == nil {
		err = os.Rename(name, path)
	}
	if err != nil {
		_ = os.Remove(name)
	}
	return err
}

// DropGraph deletes the graph of instance's repository project: its file, its
// row, and its running build's Job. The switch going off and the repository
// being removed call it; pausing does not. It is best effort: a failure is
// logged, and the row then stays, so that a later sweep drops the graph
// (sweepLeftoverGraphs).
func (e *Engine) DropGraph(ctx context.Context, instance, project string) {
	if e.GraphDir == "" {
		// This install keeps no files, so there is nothing to lock.
		e.dropGraphLocked(ctx, instance, project, nil)
		return
	}
	lock, ok := e.lockGraphToDrop(ctx, instance, project, graphLockWait)
	if !ok {
		return
	}
	defer lock.Unlock()
	e.dropGraphLocked(ctx, instance, project, lock.Held)
}

// lockGraphToDrop is lockGraph for a drop. It logs a lock it did not get, and
// returns false then.
func (e *Engine) lockGraphToDrop(ctx context.Context, instance, project string, wait time.Duration) (*store.GraphLock, bool) {
	lock, err := e.lockGraph(ctx, instance, project, wait)
	if err != nil {
		e.log().Warn("code graph: couldn't lock the graph to delete it; the next sweep tries again", "instance", instance,
			"project", project, "error", e.redact(err.Error()))
		return nil, false
	}
	return lock, true
}

// dropGraphLocked is DropGraph under the lock of the file. held returns an error
// when the lock is gone; an install with no GraphDir needs none.
//
// The row goes after the file: it is what the sweep finds a graph by. A row
// without a file does no harm, as reviews then get no graph. The drop goes on
// when ctx is cancelled, but not when the term of ctx is over.
func (e *Engine) dropGraphLocked(ctx context.Context, instance, project string, held func(context.Context) error) {
	log := e.log().With("instance", instance, "project", project)
	ctx, cancel := settleCtx(ctx)
	defer cancel()
	if e.GraphDir != "" {
		// Without the lock the file can be one that another pod wrote after
		// the switch went on again.
		err := held(ctx)
		if err == nil {
			// The store checks the term by itself, the volume does not.
			err = lease.Check(ctx)
		}
		if err != nil {
			log.Warn("code graph: the graph stays, and the next sweep tries again", "error", e.redact(err.Error()))
			return
		}
		if err := os.Remove(e.graphPath(instance, project)); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Warn("code graph: couldn't delete the graph file; the next sweep tries again", "error", err.Error())
			return
		}
	}
	job, found, err := e.Store.DeleteRepoGraph(ctx, instance, project)
	if err != nil {
		log.Warn("code graph: couldn't delete the graph's row; the next sweep tries again", "error", e.redact(err.Error()))
		return
	}
	if job != "" && e.Launcher != nil {
		if err := e.Launcher.Delete(ctx, job); err != nil {
			log.Info("code graph: couldn't delete the build Job", "job", job, "error", e.redact(err.Error()))
		}
	}
	if found {
		log.Info("code graph: deleted")
	}
}

// reviewGraphURL is where run's Job downloads its graph, or "" for none: the
// install keeps graphs, a graph is stored, and the change targets the branch
// it was built from. repo has the switch on (the caller checked). A failed
// read is logged and gives no graph; it never holds the review up.
func (e *Engine) reviewGraphURL(ctx context.Context, runID, instance, project, target string) string {
	if !e.GraphsOn() {
		return ""
	}
	g, ok, err := e.Store.RepoGraph(ctx, instance, project)
	if err != nil {
		e.log().Info("code graph: couldn't read the stored graph; reviewing without it", "run", runID,
			"error", e.redact(err.Error()))
		return ""
	}
	if !ok || g.Commit == "" || g.Branch != target {
		return ""
	}
	return strings.TrimRight(e.Config.CallbackURL, "/") + "/runs/" + runID + "/graph"
}

// RunGraph opens the graph run's Job may download with token: the run is
// running and token is its result token (checked, never spent), the run is a
// review of a repository whose switch is on, and the stored graph is of the
// branch the change targets. Anything else is codegraph.ErrNoGraph. The caller closes
// the file.
func (e *Engine) RunGraph(ctx context.Context, runID, token string) (*os.File, error) {
	if !e.GraphsOn() {
		return nil, codegraph.ErrNoGraph
	}
	r, ok, err := e.Store.GraphRun(ctx, runID, hashToken(token), e.now())
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, codegraph.ErrNoGraph
	}
	if on, _, err := e.graphOn(ctx, r.Instance, r.Project); err != nil {
		return nil, err
	} else if !on {
		return nil, codegraph.ErrNoGraph
	}
	g, ok, err := e.Store.RepoGraph(ctx, r.Instance, r.Project)
	if err != nil {
		return nil, err
	}
	if !ok || g.Commit == "" || g.Branch != r.TargetBranch {
		return nil, codegraph.ErrNoGraph
	}
	f, err := os.Open(e.graphPath(r.Instance, r.Project))
	if errors.Is(err, os.ErrNotExist) {
		return nil, codegraph.ErrNoGraph
	}
	if err != nil {
		return nil, fmt.Errorf("open the graph: %w", err)
	}
	return f, nil
}
