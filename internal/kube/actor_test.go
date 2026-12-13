package kube

import (
	"encoding/json"
	"flag"
	"os"
	"testing"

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
