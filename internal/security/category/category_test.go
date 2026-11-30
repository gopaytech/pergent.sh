package category

import (
	"reflect"
	"testing"
)

func TestOf(t *testing.T) {
	cases := []struct{ rule, want string }{
		{"ATTACK-CLASSES.md#Injection", "injection"},
		{"  attack-classes.md#INJECTION\t", "injection"},
		{"ATTACK-CLASSES.md#Chained vulnerabilities and trust boundaries", "chained"},
		{"ATTACK-CLASSES.md#Chained vulnerabilities", Other},
		{"ATTACK-CLASSES.md# Injection", Other},
		{"ATTACK-CLASSES.md#Wildcard", Other},
		{"ATTACK-CLASSES.md", Other},
		{"CLIENT-SIDE.md#XSS", "client-side"},
		{"client-side.md", "client-side"},
		{"\vAI-AND-LLM.md#prompt\n", "ai-llm"},
		{"MEMORY-SAFETY-AND-BINARY.md#", "memory-safety"},
		{"security-audit", Other},
		{"injection", Other},
		{"", Other},
		{"Key", Other},
		{"ATTACK-CLASSES.md#Injection", Other},
	}
	for _, c := range cases {
		if got := Of(c.rule); got != c.want {
			t.Errorf("Of(%q) = %q, want %q", c.rule, got, c.want)
		}
	}
}

func TestKeysAndLabels(t *testing.T) {
	wantKeys := []string{"injection", "access-control", "resource-file", "crypto-secrets", "business-logic", "feature-abuse", "chained", "obvious", "web-auth", "client-side", "cloud-deployment", "supply-chain", "ai-llm", "data-isolation", "protocols-rpc", "resource-exhaustion", "memory-safety", "desktop-mobile"}
	if !reflect.DeepEqual(Keys, wantKeys) {
		t.Fatalf("Keys = %v", Keys)
	}
	wantLabels := []string{"Injection", "Access control", "Resource and file handling", "Cryptography and secrets", "Business logic", "Feature abuse and data leakage", "Chained vulnerabilities", "Obvious things", "Web and auth", "Client-side", "Cloud and deployment", "Supply chain", "AI and LLM", "Data isolation", "Protocols and RPC", "Resource exhaustion", "Memory safety", "Desktop and mobile"}
	domains := 0
	for i, k := range Keys {
		if got := Label(k); got != wantLabels[i] {
			t.Errorf("Label(%q) = %q, want %q", k, got, wantLabels[i])
		}
		if Domain(k) {
			domains++
			if i < 8 {
				t.Errorf("%q must not be a domain key", k)
			}
		}
	}
	if domains != 10 {
		t.Errorf("domain keys = %d, want 10", domains)
	}
	if Label(Other) != "Other" {
		t.Errorf("Label(other) = %q", Label(Other))
	}
	if Label("bogus") != "" {
		t.Errorf("Label(bogus) = %q", Label("bogus"))
	}
	if Domain(Other) || Domain("bogus") {
		t.Error("other and unknown keys are not domain keys")
	}
}

func TestNormalize(t *testing.T) {
	got, err := Normalize([]string{" obvious", "injection"})
	if err != nil || !reflect.DeepEqual(got, []string{"injection", "obvious"}) {
		t.Fatalf("got %v, %v", got, err)
	}
	for _, in := range [][]string{nil, {}} {
		got, err := Normalize(in)
		if err != nil || got != nil {
			t.Fatalf("Normalize(%v) = %v, %v", in, got, err)
		}
	}
	errs := []struct {
		in   []string
		want string
	}{
		{[]string{"bogus"}, `"bogus" is not a category key`},
		{[]string{"other"}, `"other" is not a category you can pick`},
		{[]string{"injection", "injection "}, `category "injection" is listed twice`},
		{[]string{""}, `"" is not a category key`},
	}
	for _, c := range errs {
		_, err := Normalize(c.in)
		if err == nil || err.Error() != c.want {
			t.Errorf("Normalize(%q) error = %v, want %q", c.in, err, c.want)
		}
	}
}
