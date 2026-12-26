package kube

import (
	"encoding/json"
	"flag"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/inputs"
)

const (
	testBase = "4f1c2a9e8b7d6c5b4a3f2e1d0c9b8a7f6e5d4c3b"
	testHead = "9a8b7c6d5e4f3a2b1c0d9e8f7a6b5c4d3e2f1a0b"
)

func testParams() JobParams {
	runID := "7f3a9c12-0b4d-4e5f-8a6b-1c2d3e4f5a6b"
	return JobParams{
		Name:           JobName(runID),
		Namespace:      "reviews",
		RunID:          runID,
		Image:          "ghcr.io/gopaytech/pergent:v0.1.0",
		Timeout:        10 * time.Minute,
		CloneAllowance: 2 * time.Minute,
		Concurrency:    4,
		MaxTurns:       40,
		RepoURL:        "https://gitlab.example.com/acme/widgets.git",
		ChangeRef:      "refs/merge-requests/42/head",
		TargetBranch:   "main",
		BaseSHA:        testBase,
		HeadSHA:        testHead,
		GitUsername:    "gitlab+deploy-token-7",
		ResultURL:      "https://pergent.example.com/runs/" + runID + "/result",
		MaxCommentSize: CommentLimitGitLab,
		LLM: config.LLM{
			Provider: "anthropic",
			Model:    "claude-sonnet-4",
		},
		Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1Gi")},
		},
		Inputs: &inputs.Inputs{
			Skills: map[string][]byte{
				"security":    []byte("# security\n"),
				"code-review": []byte("# code review\n"),
			},
			Instructions: []byte("be kind\n"),
			Previous:     []byte(`{"skills":{}}`),
		},
	}
}

func containerByName(t *testing.T, cs []corev1.Container, name string) corev1.Container {
	t.Helper()
	for _, c := range cs {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no container %q", name)
	return corev1.Container{}
}

func TestJobName(t *testing.T) {
	got := JobName("7f3a9c12-0b4d-4e5f-8a6b-1c2d3e4f5a6b")
	if got != "pergent-review-7f3a9c120b4d" {
		t.Errorf("JobName = %q", got)
	}
}

// The deadline leaves 6 minutes after the review timeout to send the result:
// the pergent CLI retries it for up to 5 minutes.
func TestDeadline(t *testing.T) {
	if got := Deadline(10*time.Minute, 2*time.Minute); got != 18*time.Minute {
		t.Errorf("Deadline = %v, want 18m", got)
	}
}

func TestCloneAllowance(t *testing.T) {
	for _, c := range []struct {
		secs int
		want time.Duration
	}{{0, 2 * time.Minute}, {30, 2 * time.Minute}, {60, 2 * time.Minute}, {90, 3 * time.Minute}, {300, 10 * time.Minute}} {
		if got := CloneAllowance(c.secs, 0); got != c.want {
			t.Errorf("CloneAllowance(%d) = %v, want %v", c.secs, got, c.want)
		}
	}
}

func TestBuildJobShape(t *testing.T) {
	p := testParams()
	j := BuildJob(p)

	if j.Name != p.Name || j.Namespace != "reviews" {
		t.Errorf("name/namespace = %s/%s", j.Namespace, j.Name)
	}
	wantLabels := map[string]string{"app.kubernetes.io/managed-by": "pergent-sh", "pergent.sh/run": p.RunID}
	for k, v := range wantLabels {
		if j.Labels[k] != v {
			t.Errorf("job label %s = %q", k, j.Labels[k])
		}
		if j.Spec.Template.Labels[k] != v {
			t.Errorf("pod label %s = %q", k, j.Spec.Template.Labels[k])
		}
	}
	s := j.Spec
	if s.BackoffLimit == nil || *s.BackoffLimit != 0 {
		t.Errorf("backoffLimit = %v", s.BackoffLimit)
	}
	if s.ActiveDeadlineSeconds == nil || *s.ActiveDeadlineSeconds != 600+360+120 {
		t.Errorf("activeDeadlineSeconds = %v, want 1080", s.ActiveDeadlineSeconds)
	}
	if s.TTLSecondsAfterFinished == nil || *s.TTLSecondsAfterFinished != 3600 {
		t.Errorf("ttlSecondsAfterFinished = %v", s.TTLSecondsAfterFinished)
	}
	if s.Suspend != nil && *s.Suspend {
		t.Errorf("BuildJob must not suspend; Launch does")
	}
	pod := s.Template.Spec
	if pod.RestartPolicy != corev1.RestartPolicyNever {
		t.Errorf("restartPolicy = %q", pod.RestartPolicy)
	}
	if pod.TerminationGracePeriodSeconds == nil || *pod.TerminationGracePeriodSeconds != 30 {
		t.Errorf("terminationGracePeriodSeconds = %v", pod.TerminationGracePeriodSeconds)
	}
	if pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken {
		t.Errorf("automountServiceAccountToken must be false")
	}
	if pod.EnableServiceLinks == nil || *pod.EnableServiceLinks {
		t.Errorf("enableServiceLinks must be false")
	}
	if len(pod.InitContainers) != 1 || len(pod.Containers) != 1 {
		t.Fatalf("containers: %d init, %d main", len(pod.InitContainers), len(pod.Containers))
	}
	for _, c := range append(append([]corev1.Container{}, pod.InitContainers...), pod.Containers...) {
		if c.Image != p.Image {
			t.Errorf("%s image = %q", c.Name, c.Image)
		}
		sc := c.SecurityContext
		if sc == nil || sc.AllowPrivilegeEscalation == nil || *sc.AllowPrivilegeEscalation {
			t.Errorf("%s: allowPrivilegeEscalation must be false", c.Name)
		}
		if sc == nil || sc.Capabilities == nil || len(sc.Capabilities.Drop) != 1 || sc.Capabilities.Drop[0] != "ALL" {
			t.Errorf("%s: capabilities must drop ALL", c.Name)
		}
	}

	// volumes
	vols := map[string]corev1.Volume{}
	for _, v := range pod.Volumes {
		vols[v.Name] = v
	}
	if vols["work"].EmptyDir == nil {
		t.Errorf("work must be an emptyDir")
	}
	if got := vols["work"].EmptyDir.SizeLimit; got != nil {
		t.Errorf("work size limit = %v with no WorkSize, want none", got)
	}
	cm := vols["inputs"].ConfigMap
	if cm == nil || cm.Name != p.Name+"-inputs" || len(cm.Items) == 0 {
		t.Errorf("inputs volume = %+v", vols["inputs"])
	}

	// init container
	init := containerByName(t, pod.InitContainers, "checkout")
	if len(init.Command) != 3 || init.Command[0] != "sh" || init.Command[1] != "-ec" || init.Command[2] != checkoutScript {
		t.Errorf("checkout command = %q", init.Command)
	}
	env := map[string]corev1.EnvVar{}
	for _, e := range init.Env {
		env[e.Name] = e
	}
	for k, v := range map[string]string{
		"REPO_URL": p.RepoURL, "MR_REF": "refs/merge-requests/42/head", "TARGET_BRANCH": "main",
		"BASE_SHA": testBase, "HEAD_SHA": testHead, "GIT_USERNAME": "gitlab+deploy-token-7",
	} {
		if env[k].Value != v {
			t.Errorf("init env %s = %q, want %q", k, env[k].Value, v)
		}
	}
	if _, ok := env["MR_IID"]; ok {
		t.Errorf("init env still carries MR_IID")
	}
	if len(init.VolumeMounts) != 1 || init.VolumeMounts[0].Name != "work" || init.VolumeMounts[0].MountPath != "/work" {
		t.Errorf("init mounts = %+v", init.VolumeMounts)
	}

	// main container
	main := containerByName(t, pod.Containers, "pergent")
	if len(main.Command) != 1 || main.Command[0] != "pergent" {
		t.Errorf("command = %q", main.Command)
	}
	wantArgs := []string{
		"agent", "--repo-path=/work/repo", "--base=" + testBase, "--head=" + testHead,
		"--skills-dir=/in/skills", "--instructions=/in/instructions.md", "--previous=/in/previous.json",
		"--scrub-instructions", "--timeout=10m0s", "--concurrency=4", "--max-turns=40", "--max-comment-size=990000",
		"--result-url=" + p.ResultURL,
	}
	if strings.Join(main.Args, "\n") != strings.Join(wantArgs, "\n") {
		t.Errorf("args =\n%q\nwant\n%q", main.Args, wantArgs)
	}
	menv := map[string]corev1.EnvVar{}
	for _, e := range main.Env {
		menv[e.Name] = e
	}
	if menv["OPENCODE_PROVIDER"].Value != "anthropic" || menv["OPENCODE_MODEL"].Value != "claude-sonnet-4" {
		t.Errorf("provider/model env = %+v / %+v", menv["OPENCODE_PROVIDER"], menv["OPENCODE_MODEL"])
	}
	if _, ok := menv["OPENCODE_BASE_URL"]; ok {
		t.Errorf("OPENCODE_BASE_URL must be absent when unset")
	}
	mounts := map[string]corev1.VolumeMount{}
	for _, m := range main.VolumeMounts {
		mounts[m.Name] = m
	}
	if mounts["work"].MountPath != "/work" || mounts["inputs"].MountPath != "/in" || !mounts["inputs"].ReadOnly {
		t.Errorf("main mounts = %+v", main.VolumeMounts)
	}
	if main.Resources.Requests.Memory().String() != "1Gi" {
		t.Errorf("resources not applied: %+v", main.Resources)
	}

	p.LLM.BaseURL = "https://llm.example.com/v1"
	main = containerByName(t, BuildJob(p).Spec.Template.Spec.Containers, "pergent")
	for _, e := range main.Env {
		if e.Name == "OPENCODE_BASE_URL" && e.Value == "https://llm.example.com/v1" {
			return
		}
	}
	t.Errorf("OPENCODE_BASE_URL missing when set")
}

func secretRefs(c corev1.Container) (keys []string, names map[string]bool) {
	names = map[string]bool{}
	for _, e := range c.Env {
		if r := e.ValueFrom; r != nil && r.SecretKeyRef != nil {
			keys = append(keys, r.SecretKeyRef.Key)
			names[r.SecretKeyRef.Name] = true
		}
	}
	return
}

func TestSecretsSplitPerContainer(t *testing.T) {
	p := testParams()
	j := BuildJob(p)
	pod := j.Spec.Template.Spec

	init := containerByName(t, pod.InitContainers, "checkout")
	keys, names := secretRefs(init)
	if strings.Join(keys, ",") != "git-token" || !names[p.Name+"-secrets"] || len(names) != 1 {
		t.Errorf("init secret refs = %v %v", keys, names)
	}
	main := containerByName(t, pod.Containers, "pergent")
	keys, names = secretRefs(main)
	got := map[string]bool{}
	for _, k := range keys {
		got[k] = true
	}
	if len(keys) != 2 || !got["llm-api-key"] || !got["result-token"] || !names[p.Name+"-secrets"] || len(names) != 1 {
		t.Errorf("main secret refs = %v %v", keys, names)
	}
	for _, c := range append(append([]corev1.Container{}, pod.InitContainers...), pod.Containers...) {
		if len(c.EnvFrom) != 0 {
			t.Errorf("%s uses envFrom", c.Name)
		}
	}
	for _, v := range pod.Volumes {
		if v.Secret != nil {
			t.Errorf("secret volume %q mounted", v.Name)
		}
	}

	// No literal token anywhere in the Job or ConfigMap.
	s := Secrets{GitToken: "glpat-GITSECRET-1a2b3c", LLMKey: "sk-LLMSECRET-4d5e6f", ResultToken: "RESULTSECRET-7a8b9c"}
	owner := j.DeepCopy()
	owner.UID = "uid-1"
	for name, obj := range map[string]any{"job": j, "configmap": BuildConfigMap(p, owner)} {
		b, err := json.Marshal(obj)
		if err != nil {
			t.Fatal(err)
		}
		for _, tok := range []string{s.GitToken, s.LLMKey, s.ResultToken} {
			if strings.Contains(string(b), tok) {
				t.Errorf("%s contains token %q", name, tok)
			}
		}
	}
	// ... and they are in the Secret.
	sec := BuildSecret(p, owner, s)
	if sec.Name != p.Name+"-secrets" || sec.Type != corev1.SecretTypeOpaque {
		t.Errorf("secret = %s %s", sec.Name, sec.Type)
	}
	if string(sec.Data["git-token"]) != s.GitToken || string(sec.Data["llm-api-key"]) != s.LLMKey || string(sec.Data["result-token"]) != s.ResultToken || len(sec.Data) != 3 {
		t.Errorf("secret data = %v", sec.Data)
	}
	for _, o := range []struct {
		kind string
		refs []metaRef
	}{{"secret", refsOf(sec.OwnerReferences)}, {"configmap", refsOf(BuildConfigMap(p, owner).OwnerReferences)}} {
		if len(o.refs) != 1 || o.refs[0] != (metaRef{"batch/v1", "Job", p.Name, "uid-1", false}) {
			t.Errorf("%s ownerRefs = %+v", o.kind, o.refs)
		}
	}
}

type metaRef struct {
	APIVersion, Kind, Name, UID string
	Controller                  bool
}

func refsOf(in []metav1.OwnerReference) []metaRef {
	var out []metaRef
	for _, r := range in {
		c := false
		if r.Controller != nil {
			c = *r.Controller
		}
		out = append(out, metaRef{r.APIVersion, r.Kind, r.Name, string(r.UID), c})
	}
	return out
}

func TestCheckoutScriptHasNoTokenInURL(t *testing.T) {
	p := testParams()
	if strings.Contains(p.RepoURL, "@") {
		t.Fatalf("test URL has userinfo")
	}
	init := containerByName(t, BuildJob(p).Spec.Template.Spec.InitContainers, "checkout")
	for _, e := range init.Env {
		if e.Name == "REPO_URL" && (strings.Contains(e.Value, "@") || strings.Contains(e.Value, "token")) {
			t.Errorf("REPO_URL carries credentials: %q", e.Value)
		}
	}
	for _, line := range strings.Split(checkoutScript, "\n") {
		if strings.Contains(line, "git config") && strings.Contains(line, "TOKEN") {
			t.Errorf("script writes the token to git config: %q", line)
		}
		if strings.Contains(line, "remote add") && strings.Contains(line, "TOKEN") {
			t.Errorf("script puts the token in the remote: %q", line)
		}
	}
	for _, must := range []string{
		"GIT_CONFIG_KEY_0=http.extraHeader",
		"git config core.hooksPath /dev/null",
		"git remote set-url --push origin pergent-push-disabled:",
		`git remote add origin "$REPO_URL"`,
		`git checkout -q --detach "$HEAD_SHA"`,
	} {
		if !strings.Contains(checkoutScript, must) {
			t.Errorf("script lacks %q", must)
		}
	}
}

func TestArgsOptionalInputs(t *testing.T) {
	p := testParams()
	p.Inputs = &inputs.Inputs{Skills: map[string][]byte{"a": []byte("x")}}
	main := containerByName(t, BuildJob(p).Spec.Template.Spec.Containers, "pergent")
	for _, a := range main.Args {
		if strings.HasPrefix(a, "--instructions") || strings.HasPrefix(a, "--previous") || strings.HasPrefix(a, "--carried") {
			t.Errorf("unexpected arg %q", a)
		}
	}
	cm := BuildConfigMap(p, nil)
	if _, ok := cm.Data["instructions.md"]; ok {
		t.Errorf("instructions.md present")
	}
	if _, ok := cm.Data["previous.json"]; ok {
		t.Errorf("previous.json present")
	}
	if _, ok := cm.Data["carried.json"]; ok {
		t.Errorf("carried.json present")
	}
	vol := BuildJob(p).Spec.Template.Spec.Volumes
	for _, v := range vol {
		if v.ConfigMap != nil && len(v.ConfigMap.Items) != 1 {
			t.Errorf("items = %+v", v.ConfigMap.Items)
		}
	}
}

// The carried files go to the Job like the previous result: an argument, a
// ConfigMap key and an item.
func TestCarriedInputs(t *testing.T) {
	p := testParams()
	p.Inputs.Carried = []byte(`{"security":["a.go"]}`)
	main := containerByName(t, BuildJob(p).Spec.Template.Spec.Containers, "pergent")
	if !slices.Contains(main.Args, "--carried=/in/carried.json") {
		t.Errorf("args = %q", main.Args)
	}
	if got := BuildConfigMap(p, nil).Data["carried.json"]; got != `{"security":["a.go"]}` {
		t.Errorf("carried.json = %q", got)
	}
	var found bool
	for _, v := range BuildJob(p).Spec.Template.Spec.Volumes {
		if v.ConfigMap == nil {
			continue
		}
		for _, it := range v.ConfigMap.Items {
			if it.Key == "carried.json" && it.Path == "carried.json" {
				found = true
			}
		}
	}
	if !found {
		t.Errorf("no carried.json item in the inputs volume")
	}
}

// The deleted-files switch goes to the Job as an environment variable, not an
// argument, and only when it is on: off leaves the Job as it was before.
func TestCheckDeletedEnv(t *testing.T) {
	envOf := func(p JobParams) []corev1.EnvVar {
		return containerByName(t, BuildJob(p).Spec.Template.Spec.Containers, "pergent").Env
	}
	p := testParams()
	off := BuildJob(p)
	for _, e := range envOf(p) {
		if e.Name == "PERGENT_CHECK_DELETED" {
			t.Errorf("PERGENT_CHECK_DELETED = %q with the switch off", e.Value)
		}
	}

	p.CheckDeleted = true
	var got []string
	for _, e := range envOf(p) {
		if e.Name == "PERGENT_CHECK_DELETED" {
			got = append(got, e.Value)
		}
	}
	if len(got) != 1 || got[0] != "true" {
		t.Errorf("PERGENT_CHECK_DELETED = %q, want one value \"true\"", got)
	}
	main := containerByName(t, BuildJob(p).Spec.Template.Spec.Containers, "pergent")
	for _, a := range main.Args {
		if strings.Contains(a, "check-deleted") {
			t.Errorf("unexpected arg %q", a)
		}
	}

	p.CheckDeleted = false
	if !reflect.DeepEqual(BuildJob(p), off) {
		t.Error("a Job with the switch off differs from one built before")
	}
}

// The dismissals go to the Job as an environment variable, not an argument:
// an older image ignores a variable it doesn't know and exits 2 on a flag.
func TestBuildJobDismissals(t *testing.T) {
	p := testParams()
	p.Inputs.Dismissals = []byte(`{"security":[]}`)
	main := containerByName(t, BuildJob(p).Spec.Template.Spec.Containers, "pergent")
	var got string
	for _, e := range main.Env {
		if e.Name == "PERGENT_DISMISSALS" {
			got = e.Value
		}
	}
	if got != "/in/dismissals.json" {
		t.Errorf("PERGENT_DISMISSALS = %q", got)
	}
	for _, a := range main.Args {
		if strings.HasPrefix(a, "--dismissals") {
			t.Errorf("unexpected arg %q", a)
		}
	}
	if got := BuildConfigMap(p, nil).Data["dismissals.json"]; got != `{"security":[]}` {
		t.Errorf("dismissals.json = %q", got)
	}
	var found bool
	for _, v := range BuildJob(p).Spec.Template.Spec.Volumes {
		if v.ConfigMap == nil {
			continue
		}
		for _, it := range v.ConfigMap.Items {
			if it.Key == "dismissals.json" && it.Path == "dismissals.json" {
				found = true
			}
		}
	}
	if !found {
		t.Errorf("no dismissals.json item in the inputs volume")
	}

	p.Inputs.Dismissals = nil
	main = containerByName(t, BuildJob(p).Spec.Template.Spec.Containers, "pergent")
	for _, e := range main.Env {
		if e.Name == "PERGENT_DISMISSALS" {
			t.Errorf("PERGENT_DISMISSALS set without dismissals")
		}
	}
	if _, ok := BuildConfigMap(p, nil).Data["dismissals.json"]; ok {
		t.Errorf("dismissals.json present without dismissals")
	}
	for _, v := range BuildJob(p).Spec.Template.Spec.Volumes {
		if v.ConfigMap == nil {
			continue
		}
		for _, it := range v.ConfigMap.Items {
			if it.Key == "dismissals.json" {
				t.Errorf("dismissals.json item without dismissals")
			}
		}
	}
}

func TestConfigMapItems(t *testing.T) {
	p := testParams()
	owner := &batchv1.Job{}
	owner.Name = p.Name
	owner.UID = "u"
	cm := BuildConfigMap(p, owner)
	if cm.Name != p.Name+"-inputs" || cm.Namespace != "reviews" {
		t.Errorf("cm = %s/%s", cm.Namespace, cm.Name)
	}
	// sorted: code-review=0, security=1
	if cm.Data["skill-0.md"] != "# code review\n" || cm.Data["skill-1.md"] != "# security\n" {
		t.Errorf("skills data = %v", cm.Data)
	}
	if cm.Data["instructions.md"] != "be kind\n" || cm.Data["previous.json"] != `{"skills":{}}` || len(cm.Data) != 4 {
		t.Errorf("data = %v", cm.Data)
	}
	var items []corev1.KeyToPath
	for _, v := range BuildJob(p).Spec.Template.Spec.Volumes {
		if v.ConfigMap != nil {
			items = v.ConfigMap.Items
		}
	}
	want := map[string]string{
		"skill-0.md": "skills/code-review.md", "skill-1.md": "skills/security.md",
		"instructions.md": "instructions.md", "previous.json": "previous.json",
	}
	if len(items) != len(want) {
		t.Fatalf("items = %+v", items)
	}
	for _, it := range items {
		if want[it.Key] != it.Path {
			t.Errorf("item %s -> %s, want %s", it.Key, it.Path, want[it.Key])
		}
		if _, ok := cm.Data[it.Key]; !ok {
			t.Errorf("item key %s not in data", it.Key)
		}
	}

	// ci-results.md is an item and a key only with content.
	p.Inputs.CIResults = []byte("Job test: passed")
	cm = BuildConfigMap(p, owner)
	if cm.Data["ci-results.md"] != "Job test: passed" || len(cm.Data) != 5 {
		t.Errorf("data with ci results = %v", cm.Data)
	}
	items = nil
	for _, v := range BuildJob(p).Spec.Template.Spec.Volumes {
		if v.ConfigMap != nil {
			items = v.ConfigMap.Items
		}
	}
	var sawCI bool
	for _, it := range items {
		if it.Key == "ci-results.md" && it.Path == "ci-results.md" {
			sawCI = true
		}
	}
	if !sawCI || len(items) != len(want)+1 {
		t.Errorf("items with ci results = %+v", items)
	}

	p.Inputs.CIResults = nil
	cm = BuildConfigMap(p, owner)
	if _, ok := cm.Data["ci-results.md"]; ok || len(cm.Data) != 4 {
		t.Errorf("data without ci results = %v", cm.Data)
	}
}

// wantCheckoutScript is the exact script the init container runs. The token
// travels only through GIT_CONFIG env, never on disk, so every byte matters.
const wantCheckoutBase = `set -eu
export GIT_CONFIG_COUNT=1
export GIT_CONFIG_KEY_0=http.extraHeader
export GIT_CONFIG_VALUE_0="Authorization: Basic $(printf '%s:%s' "$GIT_USERNAME" "$GIT_TOKEN" | base64 -w0)"
git init -q /work/repo
cd /work/repo
git config core.hooksPath /dev/null
git remote add origin "$REPO_URL"
git remote set-url --push origin pergent-push-disabled:
if ! git fetch -q --no-tags --depth=1 origin "$BASE_SHA" "$HEAD_SHA"; then
  echo "fetch by SHA failed; falling back to $MR_REF and $TARGET_BRANCH" >&2
  git fetch -q --no-tags --depth=1 origin "$MR_REF"
  depth=50
  until git cat-file -e "$BASE_SHA^{commit}" 2>/dev/null; do
    if [ "$depth" -gt 3200 ]; then echo "merge base $BASE_SHA not found within depth 3200" >&2; exit 1; fi
    git fetch -q --no-tags --depth="$depth" origin "$TARGET_BRANCH"
    depth=$((depth * 2))
  done
fi
git checkout -q --detach "$HEAD_SHA"
`

// The checkout script starts with the one a review without linked
// repositories has always run (wantCheckoutBase, byte for byte), and what
// follows is one block that runs only when LINKED_CLONES is set. The block
// itself is pinned by the checkout script tests in linked_test.go.
func TestCheckoutScriptIsExact(t *testing.T) {
	if !strings.HasPrefix(checkoutScript, wantCheckoutBase) {
		t.Errorf("checkout.sh does not start with the expected script:\n got:\n%s\nwant:\n%s", checkoutScript, wantCheckoutBase)
	}
	// What follows runs only for linked repositories.
	rest := strings.TrimPrefix(checkoutScript, wantCheckoutBase)
	if !strings.HasPrefix(rest, "if [ -n \"${LINKED_CLONES:-}\" ]; then\n") || !strings.HasSuffix(rest, "\nfi\n") {
		t.Errorf("the linked repositories block is not one guarded block:\n%s", rest)
	}
	// A target is cloned from its default branch alone.
	if !strings.Contains(rest, "--single-branch") {
		t.Errorf("the linked repositories block clones every branch:\n%s", rest)
	}
}

// The comment limit is the platform's; an unset one is the smaller, GitHub's.
func TestBuildJobCommentLimit(t *testing.T) {
	for in, want := range map[int]string{
		CommentLimitGitLab: "--max-comment-size=990000",
		CommentLimitGitHub: "--max-comment-size=60000",
		0:                  "--max-comment-size=60000",
	} {
		p := testParams()
		p.MaxCommentSize = in
		args := containerByName(t, BuildJob(p).Spec.Template.Spec.Containers, "pergent").Args
		n := 0
		for _, a := range args {
			if strings.HasPrefix(a, "--max-comment-size=") {
				n++
				if a != want {
					t.Errorf("MaxCommentSize %d: arg %q, want %q", in, a, want)
				}
			}
		}
		if n != 1 {
			t.Errorf("MaxCommentSize %d: %d --max-comment-size args, want 1", in, n)
		}
	}
}

// Inputs with instructions and nothing else (a quiet review of a repository
// with no instructions of its own) still reach the Job.
func TestBuildJobInstructionsOnly(t *testing.T) {
	p := testParams()
	p.Inputs = &inputs.Inputs{
		Skills:       map[string][]byte{"a": []byte("x")},
		Instructions: []byte("\n# Quiet review\n\nline\n"),
	}
	main := containerByName(t, BuildJob(p).Spec.Template.Spec.Containers, "pergent")
	if !slices.Contains(main.Args, "--instructions=/in/instructions.md") {
		t.Errorf("args %v lack --instructions", main.Args)
	}
	for _, a := range main.Args {
		if strings.HasPrefix(a, "--previous") || strings.HasPrefix(a, "--carried") {
			t.Errorf("unexpected arg %q", a)
		}
	}
	cm := BuildConfigMap(p, nil)
	if cm.Data["instructions.md"] != "\n# Quiet review\n\nline\n" {
		t.Errorf("instructions.md = %q", cm.Data["instructions.md"])
	}
	found := false
	for _, v := range BuildJob(p).Spec.Template.Spec.Volumes {
		if v.ConfigMap == nil {
			continue
		}
		for _, it := range v.ConfigMap.Items {
			if it.Key == "instructions.md" && it.Path == "instructions.md" {
				found = true
			}
		}
	}
	if !found {
		t.Error("no volume item for instructions.md")
	}
}

// A change's author decides how much the checkout takes, so the work volume is
// limited, as a fetch or scan Job's is.
func TestBuildJobLimitsWorkVolume(t *testing.T) {
	p := testParams()
	p.WorkSize = resource.MustParse("20Gi")
	job := BuildJob(p)
	for _, v := range job.Spec.Template.Spec.Volumes {
		if v.Name == "work" {
			if v.EmptyDir == nil || v.EmptyDir.SizeLimit == nil || v.EmptyDir.SizeLimit.String() != "20Gi" {
				t.Fatalf("work volume = %+v", v.EmptyDir)
			}
			return
		}
	}
	t.Fatal("no work volume")
}

func TestBuildJobDescription(t *testing.T) {
	env := func(p JobParams) (string, bool) {
		for _, e := range containerByName(t, BuildJob(p).Spec.Template.Spec.Containers, "pergent").Env {
			if e.Name == "PERGENT_CHANGE_DESCRIPTION" {
				return e.Value, true
			}
		}
		return "", false
	}
	item := func(p JobParams) bool {
		for _, v := range BuildJob(p).Spec.Template.Spec.Volumes {
			if v.ConfigMap == nil {
				continue
			}
			for _, it := range v.ConfigMap.Items {
				if it.Key == "change-description.md" && it.Path == "change-description.md" {
					return true
				}
			}
		}
		return false
	}

	p := testParams()
	p.Inputs.Description = []byte("Fix it")
	if got, _ := env(p); got != "/in/change-description.md" {
		t.Errorf("PERGENT_CHANGE_DESCRIPTION = %q", got)
	}
	// A flag would make an older image exit 2.
	for _, a := range containerByName(t, BuildJob(p).Spec.Template.Spec.Containers, "pergent").Args {
		if strings.HasPrefix(a, "--change-description") {
			t.Errorf("unexpected arg %q", a)
		}
	}
	if got := BuildConfigMap(p, nil).Data["change-description.md"]; got != "Fix it" {
		t.Errorf("change-description.md = %q", got)
	}
	if !item(p) {
		t.Error("no change-description.md item in the inputs volume")
	}

	p.Inputs.Description = nil
	if _, ok := env(p); ok {
		t.Error("PERGENT_CHANGE_DESCRIPTION set without a description")
	}
	if _, ok := BuildConfigMap(p, nil).Data["change-description.md"]; ok {
		t.Error("change-description.md present without a description")
	}
	if item(p) {
		t.Error("change-description.md item without a description")
	}
}

func TestBuildJobCIResults(t *testing.T) {
	env := func(p JobParams) (string, bool) {
		for _, e := range containerByName(t, BuildJob(p).Spec.Template.Spec.Containers, "pergent").Env {
			if e.Name == "PERGENT_CI_RESULTS" {
				return e.Value, true
			}
		}
		return "", false
	}
	item := func(p JobParams) bool {
		for _, v := range BuildJob(p).Spec.Template.Spec.Volumes {
			if v.ConfigMap == nil {
				continue
			}
			for _, it := range v.ConfigMap.Items {
				if it.Key == "ci-results.md" && it.Path == "ci-results.md" {
					return true
				}
			}
		}
		return false
	}

	p := testParams()
	p.Inputs.CIResults = []byte("Job test: passed")
	if got, _ := env(p); got != "/in/ci-results.md" {
		t.Errorf("PERGENT_CI_RESULTS = %q", got)
	}
	// A flag would make an older image exit 2.
	for _, a := range containerByName(t, BuildJob(p).Spec.Template.Spec.Containers, "pergent").Args {
		if strings.HasPrefix(a, "--ci-results") {
			t.Errorf("unexpected arg %q", a)
		}
	}
	if got := BuildConfigMap(p, nil).Data["ci-results.md"]; got != "Job test: passed" {
		t.Errorf("ci-results.md = %q", got)
	}
	if !item(p) {
		t.Error("no ci-results.md item in the inputs volume")
	}

	p.Inputs.CIResults = nil
	if _, ok := env(p); ok {
		t.Error("PERGENT_CI_RESULTS set without ci results")
	}
	if _, ok := BuildConfigMap(p, nil).Data["ci-results.md"]; ok {
		t.Error("ci-results.md present without ci results")
	}
	if item(p) {
		t.Error("ci-results.md item without ci results")
	}
}

func tracedParams() JobParams {
	p := testParams()
	p.Instance = "gitlab"
	p.ProjectID = 123
	p.IID = 42
	p.ProjectPath = "group/sub/repo"
	p.MRURL = "https://gitlab.example.com/group/sub/repo/-/merge_requests/42"
	return p
}

func TestJobLabelsNameTheChange(t *testing.T) {
	p := tracedParams()
	job := BuildJob(p)
	want := map[string]string{
		"pergent.sh/run":               p.RunID,
		"app.kubernetes.io/managed-by": "pergent-sh",
		"pergent.sh/instance":          "gitlab",
		"pergent.sh/project-id":        "123",
		"pergent.sh/mr":                "42",
		"pergent.sh/head":              testHead,
	}
	wantNotes := map[string]string{
		"pergent.sh/project": "group/sub/repo",
		"pergent.sh/mr-url":  "https://gitlab.example.com/group/sub/repo/-/merge_requests/42",
	}
	for what, got := range map[string]map[string]string{
		"job":          job.Labels,
		"pod template": job.Spec.Template.Labels,
		"secret":       BuildSecret(p, job, Secrets{}).Labels,
		"config map":   BuildConfigMap(p, job).Labels,
	} {
		if !maps.Equal(got, want) {
			t.Errorf("%s labels = %v; want %v", what, got, want)
		}
	}
	for what, got := range map[string]map[string]string{
		"job":          job.Annotations,
		"pod template": job.Spec.Template.Annotations,
	} {
		if !maps.Equal(got, wantNotes) {
			t.Errorf("%s annotations = %v; want %v", what, got, wantNotes)
		}
	}
}

func TestJobLabelLeavesOutInvalidValue(t *testing.T) {
	p := tracedParams()
	p.Instance = "Bad/Name"
	job := BuildJob(p)
	if v, ok := job.Labels["pergent.sh/instance"]; ok {
		t.Errorf("label pergent.sh/instance = %q; want it left out", v)
	}
	for _, k := range []string{"pergent.sh/project-id", "pergent.sh/mr", "pergent.sh/head"} {
		if job.Labels[k] == "" {
			t.Errorf("label %s is missing", k)
		}
	}
}

func TestJobLabelsWithoutTracingAreToday(t *testing.T) {
	p := testParams()
	p.HeadSHA = ""
	job := BuildJob(p)
	if len(job.Labels) != 2 || len(job.Spec.Template.Labels) != 2 {
		t.Errorf("labels = %v, %v; want only the run and managed-by", job.Labels, job.Spec.Template.Labels)
	}
	if job.Annotations != nil || job.Spec.Template.Annotations != nil {
		t.Errorf("annotations = %v, %v; want none", job.Annotations, job.Spec.Template.Annotations)
	}
}

var updateReviewJob = flag.Bool("update", false, "rewrite testdata/review-job.golden.json (only when a review Job changes on purpose)")

// goldenParams sets every optional input of a review Job, so the golden holds
// each part a later change could move.
func goldenParams() JobParams {
	p := tracedParams()
	p.LLM.BaseURL = "https://llm.example.com/v1"
	p.WorkSize = resource.MustParse("20Gi")
	p.Inputs.Carried = []byte(`{"security":["a.go"]}`)
	p.Inputs.Dismissals = []byte(`{"security":[]}`)
	p.Inputs.Description = []byte("Title\n\nBody\n")
	p.Inputs.Linked = []byte(`[{"name":"acme/api","path":"/work/linked-1","watched":[],"can_block":false,"error":""}]`)
	p.Inputs.CIResults = []byte("lint: passed\n")
	p.LinkedClones = []LinkedClone{{Dir: "linked-1", CloneURL: "https://github.com/acme/api.git"}}
	p.CheckDeleted = true
	p.GraphURL = "http://pergent-sh:8080/runs/" + p.RunID + "/graph"
	p.GraphImage = "ghcr.io/gopaytech/pergent.sh:v0.4.0"
	return p
}

var goldenSecrets = Secrets{GitToken: "git-token-value", LLMKey: "llm-key-value", ResultToken: "result-token-value"}

// reviewGolden is a review Job, its ConfigMap and its Secret as JSON.
func reviewGolden(t *testing.T, p JobParams, s Secrets) string {
	t.Helper()
	job := BuildJob(p)
	owner := job.DeepCopy()
	owner.UID = "uid-1"
	b, err := json.MarshalIndent(map[string]any{
		"job":       job,
		"configMap": BuildConfigMap(p, owner),
		"secret":    BuildSecret(p, owner, s),
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

// A review Job, its ConfigMap and its Secret are byte for byte the ones
// pinned before review panels existed.
func TestBuildJobUnchanged(t *testing.T) {
	got := reviewGolden(t, goldenParams(), goldenSecrets)
	const path = "testdata/review-job.golden.json"
	if *updateReviewJob {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("a review Job changed:\n got:\n%s\nwant:\n%s", got, want)
	}
}

func TestBuildJobSecurityFindings(t *testing.T) {
	env := func(j *batchv1.Job) (string, bool) {
		for _, e := range containerByName(t, j.Spec.Template.Spec.Containers, "pergent").Env {
			if e.Name == "PERGENT_SECURITY_FINDINGS" {
				return e.Value, true
			}
		}
		return "", false
	}
	item := func(j *batchv1.Job) bool {
		for _, v := range j.Spec.Template.Spec.Volumes {
			if v.ConfigMap == nil {
				continue
			}
			for _, it := range v.ConfigMap.Items {
				if it.Key == "security-findings.md" && it.Path == "security-findings.md" {
					return true
				}
			}
		}
		return false
	}

	p := testParams()
	p.Inputs.SecurityFindings = []byte("- high a.go:3 sql")
	j := BuildJob(p)
	if got, _ := env(j); got != "/in/security-findings.md" {
		t.Errorf("PERGENT_SECURITY_FINDINGS = %q", got)
	}
	// A flag would make an older image exit 2.
	for _, a := range containerByName(t, j.Spec.Template.Spec.Containers, "pergent").Args {
		if strings.HasPrefix(a, "--security-findings") {
			t.Errorf("unexpected arg %q", a)
		}
	}
	if got := BuildConfigMap(p, nil).Data["security-findings.md"]; got != "- high a.go:3 sql" {
		t.Errorf("security-findings.md = %q", got)
	}
	if !item(j) {
		t.Error("no security-findings.md item in the inputs volume")
	}

	// The judge Job has neither.
	jp := judgeParams()
	jp.Inputs.SecurityFindings = []byte("- high a.go:3 sql")
	jj := BuildJob(jp)
	if _, ok := env(jj); ok || item(jj) {
		t.Error("the judge Job has the security findings")
	}
	if _, ok := BuildConfigMap(jp, nil).Data["security-findings.md"]; ok {
		t.Error("the judge ConfigMap has the security findings")
	}
	if jp.Inputs.SecurityFindings == nil {
		t.Error("BuildJob changed the caller's params")
	}

	p.Inputs.SecurityFindings = nil
	j = BuildJob(p)
	if _, ok := env(j); ok {
		t.Error("PERGENT_SECURITY_FINDINGS set without findings")
	}
	if _, ok := BuildConfigMap(p, nil).Data["security-findings.md"]; ok {
		t.Error("security-findings.md present without findings")
	}
	if item(j) {
		t.Error("security-findings.md item without findings")
	}
}

func TestBuildJobKnowledgeBase(t *testing.T) {
	t.Parallel()
	env := func(j *batchv1.Job) (string, bool) {
		for _, e := range containerByName(t, j.Spec.Template.Spec.Containers, "pergent").Env {
			if e.Name == "PERGENT_KNOWLEDGE_BASE" {
				return e.Value, true
			}
		}
		return "", false
	}
	item := func(j *batchv1.Job) bool {
		for _, v := range j.Spec.Template.Spec.Volumes {
			if v.ConfigMap == nil {
				continue
			}
			for _, it := range v.ConfigMap.Items {
				if it.Key == "knowledge-base.md" && it.Path == "knowledge-base.md" {
					return true
				}
			}
		}
		return false
	}

	p := testParams()
	p.Inputs.KnowledgeBase = []byte("# Linked docs\n")
	j := BuildJob(p)
	if got, _ := env(j); got != "/in/knowledge-base.md" {
		t.Errorf("PERGENT_KNOWLEDGE_BASE = %q", got)
	}
	// A flag would make an older image exit 2.
	for _, a := range containerByName(t, j.Spec.Template.Spec.Containers, "pergent").Args {
		if strings.Contains(a, "knowledge") {
			t.Errorf("unexpected arg %q", a)
		}
	}
	if got := BuildConfigMap(p, nil).Data["knowledge-base.md"]; got != "# Linked docs\n" {
		t.Errorf("knowledge-base.md = %q", got)
	}
	if !item(j) {
		t.Error("no knowledge-base.md item in the inputs volume")
	}

	// The judge Job has neither.
	jp := judgeParams()
	jp.Inputs.KnowledgeBase = []byte("# Linked docs\n")
	jj := BuildJob(jp)
	if _, ok := env(jj); ok || item(jj) {
		t.Error("the judge Job has the knowledge base")
	}
	if _, ok := BuildConfigMap(jp, nil).Data["knowledge-base.md"]; ok {
		t.Error("the judge ConfigMap has the knowledge base")
	}
	if jp.Inputs.KnowledgeBase == nil {
		t.Error("BuildJob changed the caller's params")
	}

	p.Inputs.KnowledgeBase = nil
	j = BuildJob(p)
	if _, ok := env(j); ok {
		t.Error("PERGENT_KNOWLEDGE_BASE set without a knowledge base")
	}
	if _, ok := BuildConfigMap(p, nil).Data["knowledge-base.md"]; ok {
		t.Error("knowledge-base.md present without a knowledge base")
	}
	if item(j) {
		t.Error("knowledge-base.md item without a knowledge base")
	}
}

// modelWindowFloor sets the version gate for a test and restores it. A test
// that calls it is serial: the gate is a package variable.
func modelWindowFloor(t *testing.T, v string) {
	t.Helper()
	old := config.ModelWindowMinVersion
	config.ModelWindowMinVersion = v
	t.Cleanup(func() { config.ModelWindowMinVersion = old })
}

type windowCase struct {
	name             string
	floor, image     string
	context, output  config.TokenCount
	wantCtx, wantOut bool
}

// windowCases are the value cases and the gate cases, shared by the review and
// the scan Job tests.
func windowCases(image func(tag string) string) []windowCase {
	const ctx, out = config.TokenCount(1_000_000), config.TokenCount(64_000)
	return []windowCase{
		{"none", "v0.14.0", image("v0.14.0"), 0, 0, false, false},
		{"both", "v0.14.0", image("v0.14.0"), ctx, out, true, true},
		{"context only", "v0.14.0", image("v0.14.0"), ctx, 0, false, false},
		{"output only", "v0.14.0", image("v0.14.0"), 0, out, false, false},
		{"gate dormant", "", image("v0.14.0"), ctx, out, false, false},
		{"image below", "v0.14.0", image("v0.13.0"), ctx, out, false, false},
		{"image above", "v0.14.0", image("v0.15.0"), ctx, out, true, true},
		{"tag main", "v0.14.0", image("main"), ctx, out, false, false},
		{"digest", "v0.14.0", "ghcr.io/x/pergent@sha256:abc123", ctx, out, false, false},
		{"no tag", "v0.14.0", "host:5000/pergent", ctx, out, false, false},
	}
}

func checkWindowEnv(t *testing.T, env []corev1.EnvVar, c windowCase) {
	t.Helper()
	for _, w := range []struct {
		name, value string
		want        bool
	}{
		{"PERGENT_CONTEXT_LIMIT", "1000000", c.wantCtx},
		{"PERGENT_OUTPUT_LIMIT", "64000", c.wantOut},
	} {
		n := 0
		for _, e := range env {
			if e.Name == w.name {
				n++
				if e.Value != w.value {
					t.Errorf("%s = %q, want %q", w.name, e.Value, w.value)
				}
			}
		}
		if want := map[bool]int{true: 1, false: 0}[w.want]; n != want {
			t.Errorf("%s appears %d times, want %d", w.name, n, want)
		}
	}
}

type compactionCase struct {
	name string
	on   bool
	// context is the entry's window and max output is set with it; 0 is none.
	context config.TokenCount
	tag     string
	want    bool
}

// compactionCases are shared by the review, scan and actor tests. A fallback
// builds its Job from the next entry, so "off" is also the Job after an entry
// that had it on.
var compactionCases = []compactionCase{
	{"on", true, 200_000, "v0.18.0", true},
	{"on with no context window", true, 0, "v0.18.0", true},
	{"off", false, 200_000, "v0.18.0", false},
	{"on with an older image", true, 200_000, "v0.17.0", false},
}

func (c compactionCase) apply(llm *config.LLM) {
	llm.Compaction, llm.ContextWindow = c.on, c.context
	if c.context != 0 {
		llm.MaxOutput = 64_000
	}
}

func checkCompactionEnv(t *testing.T, env []corev1.EnvVar, want bool) {
	t.Helper()
	var got []string
	for _, e := range env {
		if e.Name == "PERGENT_COMPACTION" {
			got = append(got, e.Value)
		}
	}
	var wanted []string
	if want {
		wanted = []string{"true"}
	}
	if !slices.Equal(got, wanted) {
		t.Errorf("PERGENT_COMPACTION values = %q, want %q", got, wanted)
	}
}

func TestBuildJobCompaction(t *testing.T) {
	jobs := []struct {
		name string
		make func() JobParams
	}{
		{"review", goldenParams},
		{"reviewer", func() JobParams {
			p := goldenParams()
			p.SkipSkillVerify = true
			p.Reviewer = "2"
			return p
		}},
		{"judge", judgeParams},
		{"api review", apiParams},
	}
	for _, j := range jobs {
		for _, c := range compactionCases {
			t.Run(j.name+"/"+c.name, func(t *testing.T) {
				p := j.make()
				p.Image = "ghcr.io/x/pergent:" + c.tag
				c.apply(&p.LLM)
				spec := BuildJob(p).Spec.Template.Spec
				checkCompactionEnv(t, containerByName(t, spec.Containers, "pergent").Env, c.want)
				for _, ic := range spec.InitContainers {
					checkCompactionEnv(t, ic.Env, false)
				}
			})
		}
	}
}

func TestBuildJobModelWindow(t *testing.T) {
	jobs := []struct {
		name string
		make func() JobParams
	}{
		{"review", goldenParams},
		{"reviewer", func() JobParams {
			p := goldenParams()
			p.SkipSkillVerify = true
			p.Reviewer = "2"
			return p
		}},
		{"judge", judgeParams},
	}
	for _, j := range jobs {
		for _, c := range windowCases(func(tag string) string { return "ghcr.io/x/pergent:" + tag }) {
			t.Run(j.name+"/"+c.name, func(t *testing.T) {
				modelWindowFloor(t, c.floor)
				base := j.make()
				base.Image = c.image
				p := j.make()
				p.Image = c.image
				p.LLM.ContextWindow, p.LLM.MaxOutput = c.context, c.output
				job := BuildJob(p)
				spec := job.Spec.Template.Spec
				checkWindowEnv(t, containerByName(t, spec.Containers, "pergent").Env, c)
				for _, ic := range spec.InitContainers {
					checkWindowEnv(t, ic.Env, windowCase{})
				}
				if !c.wantCtx && !reflect.DeepEqual(job, BuildJob(base)) {
					t.Error("a Job with no window differs from one that never had the fields")
				}
			})
		}
	}
}
