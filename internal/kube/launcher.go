package kube

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"time"
	"unicode/utf8"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
)

// Launcher creates, deletes and inspects review Jobs in one namespace.
type Launcher struct {
	Client    kubernetes.Interface
	Namespace string
	// LogStream opens a container's log; nil reads it through the pods/log
	// API of Client. Tests set it, as the fake clientset can't stream.
	LogStream func(ctx context.Context, pod, container string, tailLines int64) (io.ReadCloser, error)
}

// Launch creates the Job suspended, then its Secret and ConfigMap owned by it
// (and, for an API review, the Secret of its files), then unsuspends it, so the
// pod never starts without its inputs. A stream over FilesSecretMaxBytes is
// refused before anything is created. If anything
// fails after the Job exists, the Job (and with it the Secret and ConfigMap) is
// deleted (deleteCreated) and the original error returned.
func (l *Launcher) Launch(ctx context.Context, p JobParams, s Secrets) error {
	p.Namespace = l.Namespace
	if err := CheckReview(p); err != nil {
		return err
	}

	job := BuildJob(p)
	job.Spec.Suspend = ptr(true)
	created, err := l.Client.BatchV1().Jobs(l.Namespace).Create(ctx, job, metav1.CreateOptions{})
	if err != nil {
		if apierrors.IsAlreadyExists(err) {
			// Both stay in the chain: ErrAlreadyExists for the engine, and
			// the Kubernetes error for anyone who reads it.
			return fmt.Errorf("create job %s: %w: %w", p.Name, ErrAlreadyExists, err)
		}
		return fmt.Errorf("create job %s: %w", p.Name, err)
	}

	if err := l.attachAndStart(ctx, p, s, created); err != nil {
		// The caller's context may be what failed; clean up regardless.
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_ = l.deleteCreated(cctx, created)
		return err
	}
	return nil
}

// CheckReview refuses a linked repository that checkLinkedClones refuses and a
// stream over FilesSecretMaxBytes. Every backend asks it before it creates
// anything.
func CheckReview(p JobParams) error {
	if err := checkLinkedClones(p.LinkedClones); err != nil {
		return err
	}
	if len(p.Import) > FilesSecretMaxBytes {
		return fmt.Errorf("the files of job %s are %d bytes; a Secret holds at most %d", p.Name, len(p.Import), FilesSecretMaxBytes)
	}
	return nil
}

func (l *Launcher) attachAndStart(ctx context.Context, p JobParams, s Secrets, job *batchv1.Job) error {
	if _, err := l.Client.CoreV1().Secrets(l.Namespace).Create(ctx, BuildSecret(p, job, s), metav1.CreateOptions{}); err != nil {
		return fmt.Errorf("create secret for job %s: %w", p.Name, err)
	}
	if _, err := l.Client.CoreV1().ConfigMaps(l.Namespace).Create(ctx, BuildConfigMap(p, job), metav1.CreateOptions{}); err != nil {
		return fmt.Errorf("create inputs for job %s: %w", p.Name, err)
	}
	if p.Import != nil {
		if _, err := l.Client.CoreV1().Secrets(l.Namespace).Create(ctx, BuildFilesSecret(p, job), metav1.CreateOptions{}); err != nil {
			return fmt.Errorf("create files for job %s: %w", p.Name, err)
		}
	}
	return l.unsuspend(ctx, job)
}

// launchWithSecret is how a fetch or scan Job starts: the Job is created
// suspended, then its one Secret (secret gets the created Job, to own it),
// then the Job is unsuspended, so the pod never starts without its Secret. If
// anything fails after the Job exists, the Job (and with it the Secret) is
// deleted (deleteCreated) and the original error returned.
func (l *Launcher) launchWithSecret(ctx context.Context, job *batchv1.Job, secret func(owner *batchv1.Job) *corev1.Secret) error {
	job.Spec.Suspend = ptr(true)
	created, err := l.Client.BatchV1().Jobs(l.Namespace).Create(ctx, job, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("create job %s: %w", job.Name, err)
	}
	if err := l.startWithSecret(ctx, created, secret(created)); err != nil {
		// The caller's context may be what failed; clean up regardless.
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_ = l.deleteCreated(cctx, created)
		return err
	}
	return nil
}

func (l *Launcher) startWithSecret(ctx context.Context, job *batchv1.Job, secret *corev1.Secret) error {
	if _, err := l.Client.CoreV1().Secrets(l.Namespace).Create(ctx, secret, metav1.CreateOptions{}); err != nil {
		return fmt.Errorf("create secret for job %s: %w", job.Name, err)
	}
	return l.unsuspend(ctx, job)
}

// errNoUID is why a Job is not touched. The API server gives every object a UID. It
// takes an empty one in a patch as no check at all. To a delete with an empty one it
// always answers Conflict, which would read as "another Job has the name now".
var errNoUID = errors.New("it has no UID, so it can't be told from another Job of that name")

// unsuspend starts job, as the create returned it. The patch names its UID: a pod
// that froze since the create may send it late, when the next leader has a Job of
// its own under that name. The API server then refuses to change the UID.
func (l *Launcher) unsuspend(ctx context.Context, job *batchv1.Job) error {
	if job.UID == "" {
		return fmt.Errorf("unsuspend job %s: %w", job.Name, errNoUID)
	}
	patch := fmt.Appendf(nil, `{"metadata":{"uid":%q},"spec":{"suspend":false}}`, job.UID)
	if _, err := l.Client.BatchV1().Jobs(l.Namespace).Patch(ctx, job.Name, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("unsuspend job %s: %w", job.Name, err)
	}
	return nil
}

// deleteCreated is Delete for the cleanup of a failed launch: it deletes job, as
// the create returned it, and no other Job of that name. It may be sent late, as
// the patch of unsuspend. A Job that is gone, or whose name another one has now,
// is not an error. A Job with no UID stays, suspended: the next launch finds it
// as a leftover.
func (l *Launcher) deleteCreated(ctx context.Context, job *batchv1.Job) error {
	if job.UID == "" {
		return fmt.Errorf("delete job %s: %w", job.Name, errNoUID)
	}
	policy := metav1.DeletePropagationBackground
	err := l.Client.BatchV1().Jobs(l.Namespace).Delete(ctx, job.Name, metav1.DeleteOptions{
		PropagationPolicy: &policy, Preconditions: &metav1.Preconditions{UID: &job.UID},
	})
	if err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
		return fmt.Errorf("delete job %s: %w", job.Name, err)
	}
	return nil
}

// Delete removes the Job with background propagation, so its pods, Secret and
// ConfigMap go with it. A Job that is already gone is not an error.
func (l *Launcher) Delete(ctx context.Context, name string) error {
	policy := metav1.DeletePropagationBackground
	err := l.Client.BatchV1().Jobs(l.Namespace).Delete(ctx, name, metav1.DeleteOptions{PropagationPolicy: &policy})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete job %s: %w", name, err)
	}
	return nil
}

// DeleteFiles removes the Secret of an API review's files, which the Job's
// deletion would remove in the end. A Secret that is already gone is not an
// error.
func (l *Launcher) DeleteFiles(ctx context.Context, jobName string) error {
	err := l.Client.CoreV1().Secrets(l.Namespace).Delete(ctx, filesName(JobParams{Name: jobName}), metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete the files of job %s: %w", jobName, err)
	}
	return nil
}

// logTailLines bounds what is asked of the API server for one log.
const logTailLines = 20000

// Logs returns the last keepBytes bytes of the pergent container's log in the
// newest pod of the Job, cut on a UTF-8 boundary. It fails when the Job has
// no pod or the container has no log to give.
func (l *Launcher) Logs(ctx context.Context, jobName string, keepBytes int) (string, error) {
	return l.containerLog(ctx, jobName, containerPergent, keepBytes)
}

// CheckoutLog is Logs for the checkout init container, which clones the
// repository and any linked ones.
func (l *Launcher) CheckoutLog(ctx context.Context, jobName string, keepBytes int) (string, error) {
	return l.containerLog(ctx, jobName, containerCheckout, keepBytes)
}

// jobPods lists the pods of a Job, oldest first.
func (l *Launcher) jobPods(ctx context.Context, jobName string) ([]corev1.Pod, error) {
	pods, err := l.Client.CoreV1().Pods(l.Namespace).List(ctx, metav1.ListOptions{LabelSelector: "job-name=" + jobName})
	if err != nil {
		return nil, fmt.Errorf("list pods of job %s: %w", jobName, err)
	}
	sort.SliceStable(pods.Items, func(i, j int) bool {
		return pods.Items[i].CreationTimestamp.Before(&pods.Items[j].CreationTimestamp)
	})
	return pods.Items, nil
}

func (l *Launcher) containerLog(ctx context.Context, jobName, container string, keepBytes int) (string, error) {
	pods, err := l.jobPods(ctx, jobName)
	if err != nil {
		return "", err
	}
	if len(pods) == 0 {
		return "", fmt.Errorf("job %s has no pod", jobName)
	}
	pod := pods[len(pods)-1].Name

	stream := l.LogStream
	if stream == nil {
		stream = l.clientLogStream
	}
	body, err := stream(ctx, pod, container, logTailLines)
	if err != nil {
		return "", fmt.Errorf("read the log of pod %s: %w", pod, err)
	}
	defer body.Close()
	tail, err := readTail(body, keepBytes)
	if err != nil {
		return "", fmt.Errorf("read the log of pod %s: %w", pod, err)
	}
	return tail, nil
}

func (l *Launcher) clientLogStream(ctx context.Context, pod, container string, tailLines int64) (io.ReadCloser, error) {
	return l.Client.CoreV1().Pods(l.Namespace).GetLogs(pod, &corev1.PodLogOptions{
		Container: container, TailLines: &tailLines,
	}).Stream(ctx)
}

// readTail reads r to its end and returns its last keep bytes, without the
// partial character a cut may leave at the start. It never holds much more
// than 2*keep bytes.
func readTail(r io.Reader, keep int) (string, error) {
	if keep <= 0 {
		return "", nil
	}
	var buf []byte
	chunk := make([]byte, 32*1024)
	for {
		n, err := r.Read(chunk)
		buf = append(buf, chunk[:n]...)
		if len(buf) > 2*keep {
			buf = append(buf[:0], buf[len(buf)-keep:]...)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
	}
	if len(buf) > keep {
		buf = buf[len(buf)-keep:]
		for len(buf) > 0 && !utf8.RuneStart(buf[0]) {
			buf = buf[1:]
		}
	}
	return string(buf), nil
}

// JobSecrets reads the credentials of the Job's own Secret. They are the
// values to hide from anything its pod logged.
func (l *Launcher) JobSecrets(ctx context.Context, jobName string) (Secrets, error) {
	sec, err := l.Client.CoreV1().Secrets(l.Namespace).Get(ctx, secretsName(JobParams{Name: jobName}), metav1.GetOptions{})
	if err != nil {
		return Secrets{}, fmt.Errorf("get the secret of job %s: %w", jobName, err)
	}
	return SecretCredentials(sec), nil
}

// SecretCredentials are the credentials in the Secret of a run (BuildSecret,
// BuildSecuritySecret).
func SecretCredentials(sec *corev1.Secret) Secrets {
	return Secrets{
		GitToken:    string(sec.Data[keyGitToken]),
		LLMKey:      string(sec.Data[keyLLMKey]),
		LegacyKeyB:  string(sec.Data[keyLegacyKeyB]), // legacy, see keyLegacyKeyB
		ResultToken: string(sec.Data[keyResultToken]),
	}
}
