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

	"github.com/gopaytech/pergent.sh/internal/inputs"
)

var updateAgentJobs = flag.Bool("update-agent-jobs", false, "rewrite testdata/agent-jobs.golden.json (only when an agent Job changes on purpose)")

// agentImage is new enough for every setting that depends on the image's
// version, so the golden holds all of them.
const agentImage = "ghcr.io/gopaytech/pergent:v0.16.0"

// fullReviewParams is a review Job with every input and setting of a review.
func fullReviewParams() JobParams {
	p := goldenParams()
	p.Image = agentImage
	p.LLM.ContextWindow, p.LLM.MaxOutput = 200000, 64000
	p.Inputs.SecurityFindings = []byte("# Open findings\n")
	p.Inputs.KnowledgeBase = []byte("# Documents this change refers to\n")
	p.Inputs.Rules = []byte(`[{"source":"acme","path":"*.go","rule":"check errors"}]`)
	p.BuiltInRules = []string{"go", "sql"}
	return p
}

// bareReviewParams is a review Job with one skill and nothing else.
func bareReviewParams() JobParams {
	p := testParams()
	p.Inputs = &inputs.Inputs{Skills: map[string][]byte{"security": []byte("# security\n")}}
	p.NoBuiltInRules = true
	return p
}

// fullSecurityParams is a scan Job with every setting of a scan.
func fullSecurityParams() SecurityJobParams {
	p := testSecurityParams()
	p.Image = agentImage
	p.LLM.BaseURL = "https://llm.example.com/v1"
	p.LLM.ContextWindow, p.LLM.MaxOutput = 200000, 64000
	p.MaxSteps, p.SubagentMaxSteps, p.TokenBudget = ptr(120), ptr(40), ptr(int64(2_000_000))
	p.Proxy = "http://proxy.example.com:3128"
	p.Prior = []byte(`{"version":1}`)
	p.Categories = []string{"injection"}
	p.Resources = corev1.ResourceRequirements{
		Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("4Gi")},
	}
	return p
}

// Every shape of agent Job is byte for byte the one pinned before the parts an
// actor shares with a Job were taken out of the Job builders.
func TestAgentBuildJobUnchanged(t *testing.T) {
	noJudge := judgeParams()
	noJudge.Judge.NoJudge = true
	reviewer := goldenParams()
	reviewer.SkipSkillVerify = true
	reviewer.ReviewMemberID, reviewer.Reviewer = testReviewMemberID, "2"

	b, err := json.MarshalIndent(map[string]*batchv1.Job{
		"review":        BuildJob(fullReviewParams()),
		"review-bare":   BuildJob(bareReviewParams()),
		"api-review":    BuildJob(apiParams()),
		"reviewer":      BuildJob(reviewer),
		"judge":         BuildJob(judgeParams()),
		"no-judge":      BuildJob(noJudge),
		"security":      BuildSecurityJob(fullSecurityParams()),
		"security-bare": BuildSecurityJob(testSecurityParams()),
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got := string(b) + "\n"
	const path = "testdata/agent-jobs.golden.json"
	if *updateAgentJobs {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("an agent Job changed:\n got:\n%s\nwant:\n%s", got, want)
	}
}

// jobContainer is the Job's container of that name, init containers too.
func jobContainer(t *testing.T, j *batchv1.Job, name string) corev1.Container {
	t.Helper()
	pod := j.Spec.Template.Spec
	return containerByName(t, slices.Concat(pod.InitContainers, pod.Containers), name)
}

// literalEnv is a container's env without what it reads from a Secret.
func literalEnv(c corev1.Container, leaveOut ...string) map[string]string {
	m := map[string]string{}
	for _, e := range c.Env {
		if e.ValueFrom == nil && !slices.Contains(leaveOut, e.Name) {
			m[e.Name] = e.Value
		}
	}
	return m
}

// mountedPaths maps each file the Job mounts for the review from volume to its
// key, with the folder the volume is mounted at.
func mountedPaths(t *testing.T, j *batchv1.Job, volume, folder string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, v := range j.Spec.Template.Spec.Volumes {
		if v.Name != volume {
			continue
		}
		var items []corev1.KeyToPath
		switch {
		case v.ConfigMap != nil:
			items = v.ConfigMap.Items
		case v.Secret != nil:
			items = v.Secret.Items
		}
		for _, it := range items {
			out[folder+"/"+it.Path] = it.Key
		}
	}
	return out
}

var secretEnvNames = []string{"GIT_TOKEN", "OPENCODE_API_KEY", "PERGENT_RESULT_TOKEN"}

// An actor gets what the Job of the same params gets, and no secret.
func TestReviewActorSpecNoSecrets(t *testing.T) {
	noJudge := judgeParams()
	noJudge.Judge.NoJudge = true
	for name, p := range map[string]JobParams{
		"review": fullReviewParams(), "bare": bareReviewParams(), "api review": apiParams(),
		"judge": judgeParams(), "no judge": noJudge,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			spec, job := ReviewActorSpec(p), BuildJob(p)
			main, checkout := jobContainer(t, job, "pergent"), jobContainer(t, job, "checkout")

			if len(spec.Args) == 0 || spec.Args[0] != "agent" || !slices.Equal(spec.Args, main.Args) {
				t.Errorf("args = %v\nwant the Job's %v", spec.Args, main.Args)
			}
			if want := literalEnv(main); !maps.Equal(spec.Env, want) {
				t.Errorf("env = %v\nwant the Job's %v", spec.Env, want)
			}
			if spec.Checkout == nil {
				t.Fatal("no checkout")
			}
			if spec.Checkout.Script != checkout.Command[2] || spec.Checkout.Dir != "/workspace" {
				t.Errorf("checkout script or dir %q differs from the Job", spec.Checkout.Dir)
			}
			if want := literalEnv(checkout); !maps.Equal(spec.Checkout.Env, want) {
				t.Errorf("checkout env = %v\nwant the Job's %v", spec.Checkout.Env, want)
			}
			for _, n := range secretEnvNames {
				if _, ok := spec.Env[n]; ok {
					t.Errorf("env has %s", n)
				}
				if _, ok := spec.Checkout.Env[n]; ok {
					t.Errorf("checkout env has %s", n)
				}
			}

			got := map[string]map[string]string{"configmap": {}, "files": {}}
			for _, m := range spec.Mounts {
				got[m.Object][m.Path] = m.Key
			}
			want := map[string]map[string]string{
				"configmap": mountedPaths(t, job, "inputs", "/in"),
				"files":     mountedPaths(t, job, "files", "/files"),
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("mounts = %v\nwant the Job's %v", got, want)
			}
			data := BuildConfigMap(p, nil).Data
			for path, key := range got["configmap"] {
				if _, ok := data[key]; !ok {
					t.Errorf("%s names the key %q, which the ConfigMap has not", path, key)
				}
			}
		})
	}
}

func TestReviewActorSpecDownloads(t *testing.T) {
	t.Parallel()
	review, judge := fullReviewParams(), judgeParams()
	judge.Judge.BaseURL += "/"
	for name, c := range map[string]struct {
		p    JobParams
		want []ActorDownload
	}{
		"graph": {review, []ActorDownload{{URL: review.GraphURL, Path: "/graph/graph.json", Optional: true}}},
		"judge": {judge, []ActorDownload{
			{URL: "http://pergent-sh:8080/runs/" + judge.RunID + "/reviewers/1", Path: "/panel/reviewer-1.json"},
			{URL: "http://pergent-sh:8080/runs/" + judge.RunID + "/reviewers/2", Path: "/panel/reviewer-2.json"},
			{URL: "http://pergent-sh:8080/runs/" + judge.RunID + "/reviewers/3", Path: "/panel/reviewer-3.json"},
		}},
		"none": {bareReviewParams(), nil},
	} {
		if got := ReviewActorSpec(c.p).Downloads; !slices.Equal(got, c.want) {
			t.Errorf("%s: downloads = %+v, want %+v", name, got, c.want)
		}
	}
}

// A base URL with a user name and password in it never gets into the spec.
func TestActorSpecNoUserInfo(t *testing.T) {
	t.Parallel()
	p, s := judgeParams(), testSecurityParams()
	p.Judge.NoJudge = true
	p.LLM.BaseURL = "https://user:hunter2@llm.example.com/v1"
	s.LLM.BaseURL = p.LLM.BaseURL
	for name, spec := range map[string]ActorSpec{"review": ReviewActorSpec(p), "scan": SecurityActorSpec(s)} {
		b, err := json.Marshal(spec)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "hunter2") {
			t.Errorf("%s: the spec has the password of the base URL", name)
		}
		if spec.Env["OPENCODE_MODEL"] == "" {
			t.Errorf("%s: the spec lost its other env: %v", name, spec.Env)
		}
	}
}

// The gateway is an actor's only way out, so a scan's proxy is left out.
func TestSecurityActorSpecNoProxy(t *testing.T) {
	t.Parallel()
	p := fullSecurityParams()
	spec, main := SecurityActorSpec(p), jobContainer(t, BuildSecurityJob(p), "pergent")
	proxy := []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY",
		"http_proxy", "https_proxy", "all_proxy", "no_proxy", "PERGENT_SCAN_KEEP_PROXY"}
	for _, n := range append(slices.Clone(proxy), secretEnvNames...) {
		if _, ok := spec.Env[n]; ok {
			t.Errorf("env has %s", n)
		}
	}
	if want := literalEnv(main, proxy...); !maps.Equal(spec.Env, want) {
		t.Errorf("env = %v\nwant the Job's without the proxy %v", spec.Env, want)
	}
	if spec.Args[0] != "scan" || !slices.Equal(spec.Args, main.Args) {
		t.Errorf("args = %v\nwant the Job's %v", spec.Args, main.Args)
	}
	if spec.Checkout != nil || len(spec.Downloads) != 0 {
		t.Errorf("a scan has a checkout or downloads: %+v", spec)
	}
	if want := []ActorMount{{Path: "/in/prior.json", Object: "files", Key: "prior"}}; !slices.Equal(spec.Mounts, want) {
		t.Errorf("mounts = %+v, want %+v", spec.Mounts, want)
	}
	if got := spec.Env["PERGENT_SCAN_UPDATE_URL"]; got != p.UpdateURL {
		t.Errorf("PERGENT_SCAN_UPDATE_URL = %q, want %q", got, p.UpdateURL)
	}
	p.Prior = nil
	if m := SecurityActorSpec(p).Mounts; len(m) != 0 {
		t.Errorf("a scan with no prior file mounts %+v", m)
	}
}

func TestCloneURLs(t *testing.T) {
	t.Parallel()
	review, judge := goldenParams(), judgeParams()
	for name, c := range map[string]struct {
		p    JobParams
		want []string
	}{
		"review with a linked repository":  {review, []string{review.RepoURL, review.LinkedClones[0].CloneURL}},
		"judge clones the repository only": {judge, []string{judge.RepoURL}},
		"api review clones nothing":        {apiParams(), nil},
	} {
		if got := CloneURLs(c.p); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

// JobDeadline is the activeDeadlineSeconds of the Job.
func TestJobDeadline(t *testing.T) {
	t.Parallel()
	for name, p := range map[string]JobParams{"review": goldenParams(), "judge": judgeParams()} {
		if got, want := JobDeadline(p), time.Duration(*BuildJob(p).Spec.ActiveDeadlineSeconds)*time.Second; got != want {
			t.Errorf("%s: %v, want the Job's %v", name, got, want)
		}
	}
}

// An actor's variables are the Job's, compaction too.
func TestActorSpecCompaction(t *testing.T) {
	want := func(on bool) string {
		if on {
			return "true"
		}
		return ""
	}
	for _, c := range compactionCases {
		t.Run(c.name, func(t *testing.T) {
			p := goldenParams()
			p.Image = "ghcr.io/x/pergent:" + c.tag
			c.apply(&p.LLM)
			sp := testSecurityParams()
			sp.Image = p.Image
			c.apply(&sp.LLM)
			for name, spec := range map[string]ActorSpec{"review": ReviewActorSpec(p), "scan": SecurityActorSpec(sp)} {
				if got, ok := spec.Env["PERGENT_COMPACTION"]; ok != c.want || got != want(c.want) {
					t.Errorf("%s: PERGENT_COMPACTION = %q (set %v), want set %v", name, got, ok, c.want)
				}
			}
		})
	}
}
