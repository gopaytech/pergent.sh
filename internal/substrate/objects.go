package substrate

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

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

// lock creates the credential Secret of the run name. It is the first object
// of a launch, so it also stops a second launch of the same name: that one gets
// kube.ErrAlreadyExists and must not touch anything.
func (r *Runner) lock(ctx context.Context, name string, o runObjects) error {
	_, err := r.Kube.CoreV1().Secrets(r.Namespace).Create(ctx, o.secret, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("create the secret of actor %s: %w: %w", name, kube.ErrAlreadyExists, err)
	}
	if err != nil {
		return fmt.Errorf("create the secret of actor %s: %w", name, err)
	}
	return nil
}

// createInputs creates the objects that hold no credential.
func (r *Runner) createInputs(ctx context.Context, name string, o runObjects) error {
	if _, err := r.Kube.CoreV1().ConfigMaps(r.Namespace).Create(ctx, o.inputs, metav1.CreateOptions{}); err != nil {
		return fmt.Errorf("create the inputs of actor %s: %w", name, err)
	}
	if o.files != nil {
		if _, err := r.Kube.CoreV1().Secrets(r.Namespace).Create(ctx, o.files, metav1.CreateOptions{}); err != nil {
			return fmt.Errorf("create the files of actor %s: %w", name, err)
		}
	}
	return nil
}

// deleteObjects deletes every object of the run name, and the credential
// Secret last, because it is the lock. It tries each one and returns the first
// error. An object that is gone is not an error.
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
	err := r.Kube.CoreV1().Secrets(r.Namespace).Delete(ctx, kube.FilesName(name), metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete the files of actor %s: %w", name, err)
	}
	return nil
}
