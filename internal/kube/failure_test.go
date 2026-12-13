package kube

import (
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
)

func TestExitFailure(t *testing.T) {
	t.Parallel()
	for code, want := range map[int]Failure{
		0:   {}, // the caller knows if a result came
		1:   {Step: StepReview, Reason: "the review job failed (exit code 1)", Detail: "tail"},
		4:   {Step: StepDelivery, Reason: "the review job couldn't deliver its result (exit code 4)", Detail: "tail"},
		137: {Step: StepReview, Reason: "the review job failed (exit code 137)", Detail: "tail"},
	} {
		if got := ExitFailure(code, "tail"); got != want {
			t.Errorf("ExitFailure(%d) = %+v, want %+v", code, got, want)
		}
	}
}

func TestParseLinkedClones(t *testing.T) {
	t.Parallel()
	got := ParseLinkedClones("linked-1 https://git.example.org/a.git\n\nbroken\nlinked-2 https://git.example.org/b.git")
	want := []LinkedClone{{Dir: "linked-1", CloneURL: "https://git.example.org/a.git"}, {Dir: "linked-2", CloneURL: "https://git.example.org/b.git"}}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if got := ParseLinkedClones(""); got != nil {
		t.Errorf("got %v, want none", got)
	}
}

func TestSecretCredentials(t *testing.T) {
	t.Parallel()
	want := Secrets{GitToken: "git", LLMKey: "llm", ResultToken: "result"}
	if got := SecretCredentials(BuildSecret(JobParams{Name: "j"}, nil, want)); got != want {
		t.Error("the credentials are not the ones stored")
	}
	if got := SecretCredentials(&corev1.Secret{}); got != (Secrets{}) {
		t.Error("an empty Secret has credentials")
	}
}
