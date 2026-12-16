package substrate

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/gopaytech/pergent.sh/internal/kube"
)

// A run on Substrate has the same objects in the Jobs namespace as a Job: the
// credential Secret, the inputs ConfigMap and, for an API review or a scan with
// a prior file, the files Secret. They have no owner, so Delete removes them.
// Only the credential Secret holds credentials, and only the egress gateway
// reads it for an actor.

const (
	// keyBundle is the key of the inputs ConfigMap that holds the run's
	// kube.ActorSpec as JSON. The actor's bundle is made from it.
	keyBundle = "actor-bundle.json"

	// annotationDeadline is on the credential Secret: the time (RFC 3339) after
	// which the run is over, as the Job's activeDeadlineSeconds. Substrate has
	// no deadline of its own.
	annotationDeadline = "pergent.sh/deadline"
)

// runObjects are the Kubernetes objects of one run. files is nil for a run
// that has none.
type runObjects struct {
	secret *corev1.Secret
	inputs *corev1.ConfigMap
	files  *corev1.Secret
}

// reviewObjects are the objects of a review, a reviewer, a judge or an API
// review that must end by deadline.
func reviewObjects(p kube.JobParams, s kube.Secrets, deadline time.Time) (runObjects, error) {
	o := runObjects{secret: kube.BuildSecret(p, nil, s), inputs: kube.BuildConfigMap(p, nil)}
	if len(kube.CloneURLs(p)) > 0 {
		// The gateway can't encode a value, so it is stored as git sends it.
		o.secret.Data[KeyGitBasic] = []byte(base64.StdEncoding.EncodeToString([]byte(p.GitUsername + ":" + s.GitToken)))
	}
	if p.Import != nil {
		o.files = kube.BuildFilesSecret(p, nil)
	}
	return o, o.finish(kube.ReviewActorSpec(p), deadline)
}

// securityObjects are the objects of a security scan that must end by deadline.
func securityObjects(p kube.SecurityJobParams, llmKey, resultToken string, deadline time.Time) (runObjects, error) {
	spec := kube.SecurityActorSpec(p)
	var o runObjects
	if len(p.Prior) > 0 {
		o.files = kube.BuildSecurityFilesSecret(p)
		p.Prior = nil // not in the credential Secret too
	}
	o.secret = kube.BuildSecuritySecret(p, nil, llmKey, resultToken)
	o.inputs = &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
		Name: kube.InputsName(p.Name), Namespace: p.Namespace, Labels: o.secret.Labels,
	}}
	return o, o.finish(spec, deadline)
}

// finish adds what only a run on Substrate has: the spec and the deadline.
func (o runObjects) finish(spec kube.ActorSpec, deadline time.Time) error {
	b, err := json.Marshal(spec)
	if err != nil {
		return fmt.Errorf("encode the actor's spec: %w", err)
	}
	if o.inputs.Data == nil {
		o.inputs.Data = map[string]string{}
	}
	o.inputs.Data[keyBundle] = string(b)
	if o.secret.Annotations == nil {
		o.secret.Annotations = map[string]string{}
	}
	o.secret.Annotations[annotationDeadline] = deadline.UTC().Format(time.RFC3339)
	return nil
}

// created is what one launch made under the name of its run, each with its UID.
// The cleanup of a failed launch may be sent late, after a freeze. By then the next
// leader may have put its own things under the same name, so the cleanup deletes
// nothing that is not in here.
//
// After a create with no clear answer, such as a timeout, the cleanup looks by name
// for what it made, and takes the UID from there. What it finds is of this launch,
// or a leftover that nobody runs: the open actor run is the lock on the name. After
// a freeze that is not so, but the look and the delete are two requests, and each
// checks the term right before it is sent. A look that goes out late can return the
// UID of what the next leader made. The delete after it is then refused.
type created struct {
	objects   []createdObject
	actor     string // the UID of the actor, "" when there is none that is known
	actorLost bool   // the create of the actor had no clear answer
	// unknown is set when something may have the name that the cleanup can't
	// delete: a leftover, what it could not look for, or something that came with
	// no UID. The actor run then stays open. By it the engine's Delete and the
	// sweep find that, and they delete by name.
	unknown bool
}

type createdObject struct {
	what, name string
	uid        types.UID // "" after a create with no clear answer
	look       func(ctx context.Context) (metav1.Object, error)
	delete     func(ctx context.Context, name string, o metav1.DeleteOptions) error
}

// objectClient is the client of one kind of object.
type objectClient[T metav1.Object] interface {
	Create(ctx context.Context, o T, opts metav1.CreateOptions) (T, error)
	Get(ctx context.Context, name string, opts metav1.GetOptions) (T, error)
	Delete(ctx context.Context, name string, opts metav1.DeleteOptions) error
}

// createObject creates o and notes it in made.
func createObject[T metav1.Object](ctx context.Context, c objectClient[T], what string, o T, made *created) error {
	name := o.GetName()
	look := func(ctx context.Context) (metav1.Object, error) { return c.Get(ctx, name, metav1.GetOptions{}) }
	got, err := c.Create(ctx, o, metav1.CreateOptions{})
	switch {
	case apierrors.IsAlreadyExists(err), err == nil && got.GetUID() == "":
		made.unknown = true // a delete with an empty UID gets a Conflict every time
	case err == nil:
		made.objects = append(made.objects, createdObject{what, name, got.GetUID(), look, c.Delete})
	case !refusedCreate(err):
		made.objects = append(made.objects, createdObject{what, name, "", look, c.Delete})
	}
	return err
}

// refusedCreate says whether err, the error of a create in Kubernetes, is a clear
// no: this request made nothing. A leftover can still have the name, because some
// of these answers come before the API server looks for one. After a timeout, a
// lost connection or an internal error the object of this request may be there.
func refusedCreate(err error) bool {
	switch apierrors.ReasonForError(err) {
	case metav1.StatusReasonBadRequest, metav1.StatusReasonUnauthorized, metav1.StatusReasonForbidden, metav1.StatusReasonNotFound,
		metav1.StatusReasonConflict, metav1.StatusReasonInvalid, metav1.StatusReasonRequestEntityTooLarge, metav1.StatusReasonTooManyRequests:
		return true
	}
	return false
}

// createObjects creates the objects of the run name, whose actor run is open, and
// notes them in made. One that is there already is a leftover: the error then
// wraps kube.ErrAlreadyExists.
func (r *Runner) createObjects(ctx context.Context, name string, o runObjects, made *created) error {
	failed := func(what string, err error) error {
		if apierrors.IsAlreadyExists(err) {
			err = fmt.Errorf("%w: %w", kube.ErrAlreadyExists, err)
		}
		return fmt.Errorf("create the %s of actor %s: %w", what, name, err)
	}
	secrets, configMaps := r.Kube.CoreV1().Secrets(r.Namespace), r.Kube.CoreV1().ConfigMaps(r.Namespace)
	if err := createObject(ctx, secrets, "secret", o.secret, made); err != nil {
		return failed("secret", err)
	}
	if err := createObject(ctx, configMaps, "inputs", o.inputs, made); err != nil {
		return failed("inputs", err)
	}
	if o.files != nil {
		if err := createObject(ctx, secrets, "files", o.files, made); err != nil {
			return failed("files", err)
		}
	}
	return nil
}

// deleteCreatedObjects deletes the objects in made, the credential Secret last.
// It tries each one and returns the first error. One that is gone is not an
// error, and neither is another one that has the name now, or one that it could not
// look for: made.unknown is set.
func (r *Runner) deleteCreatedObjects(ctx context.Context, name string, made *created) error {
	var first error
	for _, o := range slices.Backward(made.objects) {
		if o.uid == "" {
			found, err := o.look(ctx)
			if apierrors.IsNotFound(err) {
				continue
			}
			if err != nil || found.GetUID() == "" {
				made.unknown = true
				continue
			}
			o.uid = found.GetUID()
		}
		err := o.delete(ctx, o.name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &o.uid}})
		switch {
		case apierrors.IsConflict(err):
			made.unknown = true
		case err != nil && !apierrors.IsNotFound(err) && first == nil:
			first = fmt.Errorf("delete the %s of actor %s: %w", o.what, name, err)
		}
	}
	return first
}

// deleteObjects deletes every object of the run name. It tries each one and
// returns the first error. An object that is gone is not an error.
func (r *Runner) deleteObjects(ctx context.Context, name string) error {
	var first error
	note := func(what string, err error) {
		if err != nil && !apierrors.IsNotFound(err) && first == nil {
			first = fmt.Errorf("delete the %s of actor %s: %w", what, name, err)
		}
	}
	secrets := r.Kube.CoreV1().Secrets(r.Namespace)
	note("inputs", r.Kube.CoreV1().ConfigMaps(r.Namespace).Delete(ctx, kube.InputsName(name), metav1.DeleteOptions{}))
	note("files", secrets.Delete(ctx, kube.FilesName(name), metav1.DeleteOptions{}))
	note("secret", secrets.Delete(ctx, kube.SecretName(name), metav1.DeleteOptions{}))
	return first
}

// DeleteFiles deletes the files Secret of the run name, which Delete would
// remove in the end. One that is gone is not an error.
func (r *Runner) DeleteFiles(ctx context.Context, name string) error {
	ctx, cancel := context.WithTimeout(ctx, removeTimeout)
	defer cancel()
	err := r.Kube.CoreV1().Secrets(r.Namespace).Delete(ctx, kube.FilesName(name), metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete the files of actor %s: %w", name, err)
	}
	return nil
}
