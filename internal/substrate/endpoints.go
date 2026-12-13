package substrate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/gopaytech/pergent.sh/internal/kube"
	"github.com/gopaytech/pergent.sh/internal/store"
	"github.com/gopaytech/pergent.sh/internal/substrate/ateapi"
)

// What the endpoints that an actor calls need from Substrate and from the
// objects of its run. The caller (internal/server) checked the actor's token
// for the name it passes.
//
// The actor gives up on an answer after 30 seconds. RemoveGit and then
// StopGitNotRemoved take at most 22 of them.

const (
	bundleVersion = 1
	bundleTimeout = 10 * time.Second

	// The modes the Job mounts the same files with: the default of a ConfigMap
	// volume, and the one set on the volume of the files Secret.
	modeConfigMap = 0o644
	modeFiles     = 0o444

	// removeGitTimeout bounds RemoveGit, every try of it.
	removeGitTimeout = 15 * time.Second
	// removeGitRetry is the wait before another try while Substrate is away.
	removeGitRetry = 500 * time.Millisecond
	// removeGitTries is how often the policy is read and written when another
	// change comes first.
	removeGitTries = 4
	// stopStoreTimeout bounds the write of StopGitNotRemoved. The delete of the
	// actor has deleteTimeout.
	stopStoreTimeout = 2 * time.Second

	// exitGitNotRemoved is the exit code of a checkout that worked, but whose
	// git credential pergent.sh could not remove. No process can end with it
	// and the status endpoint refuses it, so only pergent.sh stores it.
	exitGitNotRemoved   = 1000
	reasonGitNotRemoved = "couldn't remove the git credential"
)

// bundle is the answer of GET /actors/{name}/bundle. The client is
// `pergent actor-run`.
type bundle struct {
	Version   int                  `json:"version"`
	Args      []string             `json:"args"`
	Env       map[string]string    `json:"env"`
	Files     []bundleFile         `json:"files"`
	Downloads []kube.ActorDownload `json:"downloads"`
	Checkout  *kube.ActorCheckout  `json:"checkout"`
}

// bundleFile is a file of a bundle. Mode is a decimal number in JSON, and Data
// is base64.
type bundleFile struct {
	Path string `json:"path"`
	Mode int    `json:"mode"`
	Data []byte `json:"data"`
}

// Bundle is what the actor name needs to do its work, as JSON. It is made from
// the inputs and the files of its run. The credential Secret is never read. A
// file that is missing is an error, as it is for a Job.
func (r *Runner) Bundle(ctx context.Context, name string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, bundleTimeout)
	defer cancel()
	inputs, err := r.Kube.CoreV1().ConfigMaps(r.Namespace).Get(ctx, kube.InputsName(name), metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("get the inputs of actor %s: %w", name, err)
	}
	var spec kube.ActorSpec
	if err := json.Unmarshal([]byte(inputs.Data[keyBundle]), &spec); err != nil {
		return nil, fmt.Errorf("read the spec of actor %s: %w", name, err)
	}
	b := bundle{Version: bundleVersion, Args: spec.Args, Env: spec.Env, Downloads: spec.Downloads, Checkout: spec.Checkout}
	var files map[string][]byte // the files Secret, read when a mount needs it
	for _, m := range spec.Mounts {
		f := bundleFile{Path: m.Path}
		var ok bool
		switch m.Object {
		case kube.MountConfigMap:
			var text string
			text, ok = inputs.Data[m.Key]
			f.Mode, f.Data = modeConfigMap, []byte(text)
		case kube.MountFiles:
			if files == nil {
				sec, err := r.Kube.CoreV1().Secrets(r.Namespace).Get(ctx, kube.FilesName(name), metav1.GetOptions{})
				if err != nil {
					return nil, fmt.Errorf("get the files of actor %s: %w", name, err)
				}
				files = sec.Data
			}
			f.Mode = modeFiles
			f.Data, ok = files[m.Key]
		}
		if !ok {
			return nil, fmt.Errorf("the %s of actor %s has no key %q", m.Object, name, m.Key)
		}
		b.Files = append(b.Files, f)
	}
	raw, err := json.Marshal(b)
	if err != nil {
		return nil, fmt.Errorf("encode the bundle of actor %s: %w", name, err)
	}
	return raw, nil
}

// RemoveGit takes every git rule out of the egress policy of the actor of run,
// which is as the caller read it when it checked the actor's token. No error
// means that Substrate holds no git rule for it, also when there was none. The
// egress gateway may use the old policy for some seconds more. An actor with no
// policy at all is an error: it could not have called pergent.sh, so something
// else is wrong. The error wraps store.ErrActorClosed or store.ErrActorUnknown
// when the actor is over, also when its name is of another actor now.
//
// A policy that changed since it was read is read again, a few times. While
// Substrate is away it is tried again until removeGitTimeout.
func (r *Runner) RemoveGit(ctx context.Context, run store.ActorRun) error {
	limit, wait := r.gitTime, r.gitRetry
	if limit <= 0 {
		limit = removeGitTimeout
	}
	if wait <= 0 {
		wait = removeGitRetry
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	for conflicts := 0; ; {
		// Where it was launched: the settings may have changed since.
		err := r.call(ctx, run.Address, limit, func(ctx context.Context, api API) error { return r.removeGit(ctx, api, run) })
		again := false
		switch status.Code(err) {
		case codes.OK:
			return nil
		case codes.Aborted:
			conflicts++
			again = conflicts < removeGitTries
		case codes.Unavailable:
			select {
			case <-ctx.Done():
			case <-time.After(wait):
				again = true
			}
		}
		if !again {
			return fmt.Errorf("remove the git rule of actor %s: %w", run.Name, err)
		}
	}
}

// removeGit reads the policy of the actor of run and writes it back without the
// git rules. It writes nothing when there is none.
func (r *Runner) removeGit(ctx context.Context, api API, run store.ActorRun) error {
	ref := &ateapi.ObjectRef{Atespace: run.Atespace, Name: run.Name}
	policy, err := api.GetActorEgressPolicy(ctx, &ateapi.GetActorEgressPolicyRequest{Actor: ref, Name: policyName})
	if err != nil {
		return err
	}
	// After the read: if the name is still of this actor now, so is the policy
	// that was read. The update names its uid, so it never changes the policy
	// of a later actor.
	now, found, err := r.Store.ActorRun(ctx, run.Name)
	switch {
	case err != nil:
		return fmt.Errorf("read its actor run: %w", err)
	case !found:
		return store.ErrActorUnknown
	case now.Closed || !bytes.Equal(now.TokenHash, run.TokenHash):
		return store.ErrActorClosed
	}
	// No host is needed: a launch gives every git rule the key KeyGitBasic.
	want := &ateapi.EgressPolicy{
		Metadata: &ateapi.ResourceMetadata{
			Atespace: run.Atespace, Name: policyName,
			Uid: policy.GetMetadata().GetUid(), Version: policy.GetMetadata().GetVersion(),
		},
		Rules: WithoutGit(policy.GetRules(), nil),
	}
	if proto.Equal(&ateapi.EgressPolicy{Rules: policy.GetRules()}, &ateapi.EgressPolicy{Rules: want.Rules}) {
		return nil
	}
	_, err = api.UpdateActorEgressPolicy(ctx, &ateapi.UpdateActorEgressPolicyRequest{Actor: ref, EgressPolicy: want})
	return err
}

// StopGitNotRemoved ends run after RemoveGit failed with cause. It stores a
// failed checkout and deletes the actor. The actor run stays open and the
// objects stay: the engine reads the status, ends the review with its reason and
// deletes the rest.
//
// run is as the caller read it when it checked the actor's token. When the name
// was closed or opened again since, nothing is deleted, because it may be of
// another actor now, and the error is store.ErrActorClosed or
// store.ErrActorUnknown. Any other error says that the status was not stored or
// the actor not deleted.
func (r *Runner) StopGitNotRemoved(ctx context.Context, run store.ActorRun, cause error) error {
	// No launch takes the name between the check in the store and the delete.
	_, done := r.deleting(run.Name)
	defer done()
	sctx, cancel := context.WithTimeout(ctx, stopStoreTimeout)
	defer cancel()
	_, err := r.Store.PutActorStatus(sctx, run.Name, run.TokenHash, store.ActorStatus{
		Step: stepCheckout, ExitCode: exitGitNotRemoved, LogTail: cause.Error(), UpdatedAt: r.now(),
	})
	if errors.Is(err, store.ErrActorClosed) || errors.Is(err, store.ErrActorUnknown) {
		return err
	}
	if err != nil {
		err = fmt.Errorf("store the failed checkout of actor %s: %w", run.Name, err)
	}
	return errors.Join(err, r.deleteActor(ctx, run.Name, run.Address, run.Atespace, ""))
}
