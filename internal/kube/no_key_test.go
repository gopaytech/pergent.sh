package kube

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
)

// A model entry that needs no key runs with an empty key. Every Job that
// runs a model (a review, a judge with a judge entry, a security scan) still
// gets OPENCODE_API_KEY from its Secret, and the Secret holds the key as an
// empty value, so the variable is there and empty: nothing else changes.
func TestNoKeyJobsKeepAnEmptyKey(t *testing.T) {
	t.Parallel()
	empty := Secrets{GitToken: "git-token-value", ResultToken: "result-token-value"}
	hasKeyEnv := func(t *testing.T, env []corev1.EnvVar, secret string) {
		t.Helper()
		for _, e := range env {
			if e.Name == "OPENCODE_API_KEY" {
				if r := e.ValueFrom; r == nil || r.SecretKeyRef == nil || r.SecretKeyRef.Name != secret || r.SecretKeyRef.Key != keyLLMKey {
					t.Errorf("OPENCODE_API_KEY = %+v; want it from %s/%s", e, secret, keyLLMKey)
				}
				return
			}
		}
		t.Errorf("no OPENCODE_API_KEY in %v", env)
	}
	emptyKey := func(t *testing.T, data map[string][]byte) {
		t.Helper()
		if v, ok := data[keyLLMKey]; !ok || len(v) != 0 {
			t.Errorf("secret %s = %q, present %v; want present and empty", keyLLMKey, v, ok)
		}
	}

	t.Run("review", func(t *testing.T) {
		p := testParams()
		emptyKey(t, BuildSecret(p, nil, empty).Data)
		hasKeyEnv(t, containerByName(t, BuildJob(p).Spec.Template.Spec.Containers, "pergent").Env, p.Name+"-secrets")
	})
	t.Run("judge", func(t *testing.T) {
		p := judgeParams()
		emptyKey(t, BuildSecret(p, nil, empty).Data)
		hasKeyEnv(t, containerByName(t, BuildJob(p).Spec.Template.Spec.Containers, "pergent").Env, p.Name+"-secrets")
	})
	t.Run("security scan", func(t *testing.T) {
		p := testSecurityParams()
		emptyKey(t, BuildSecuritySecret(p, nil, "", "tok").Data)
		hasKeyEnv(t, securityEnv(p), securitySecretName(p))
	})
}
