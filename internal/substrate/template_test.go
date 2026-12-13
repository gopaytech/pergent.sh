package substrate

import (
	"regexp"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/gopaytech/pergent.sh/internal/substrate/ateapi"
)

const testImage = "ghcr.io/example/pergent:v0.16.0@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func testResources(memory string) corev1.ResourceRequirements {
	return corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m")},
		Limits: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse("2"),
			corev1.ResourceMemory: resource.MustParse(memory),
		},
	}
}

func envOf(t *testing.T, tpl *ateapi.ActorTemplate) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, e := range tpl.GetContainers()[0].GetEnv() {
		out[e.GetName()] = e.GetValue()
	}
	return out
}

// checkTemplateLikeSubstrate repeats the checks Substrate v1.0.1 makes on
// CreateActorTemplate (cmd/ateapi/internal/apivalidation/actor_template.go
// and the proto tags), for the fields this package sets.
func checkTemplateLikeSubstrate(t *testing.T, tpl *ateapi.ActorTemplate) {
	t.Helper()
	if n := tpl.GetMetadata().GetName(); len(validation.IsDNS1123Label(n)) != 0 {
		t.Errorf("template name %q is not a DNS label", n)
	}
	if tpl.GetResources().GetLimits().GetCpuMillicores() <= 0 || tpl.GetResources().GetLimits().GetMemoryBytes() <= 0 {
		t.Errorf("both cpu and memory limits are required: %v", tpl.GetResources())
	}
	if len(tpl.GetContainers()) < 1 || len(tpl.GetContainers()) > 10 || len(tpl.GetVolumes()) > 32 {
		t.Errorf("container or volume count out of range")
	}
	volumes := map[string]bool{}
	for _, v := range tpl.GetVolumes() {
		if len(validation.IsDNS1123Label(v.GetName())) != 0 {
			t.Errorf("volume name %q is not a DNS label", v.GetName())
		}
		volumes[v.GetName()] = true
		seen := map[string]bool{}
		ds := v.GetSystemInfo().GetDataSources()
		if len(ds) > 8 {
			t.Errorf("more than 8 data sources")
		}
		meta := 0
		for _, d := range ds {
			if (d.GetActorMetadata() == nil) == (d.GetTrustBundle() == nil) {
				t.Errorf("a data source must set exactly one of actor_metadata and trust_bundle")
			}
			var paths []string
			if m := d.GetActorMetadata(); m != nil {
				meta++
				if len(m.GetItems()) < 1 || len(m.GetItems()) > 8 {
					t.Errorf("actor_metadata needs 1 to 8 items")
				}
				for _, it := range m.GetItems() {
					paths = append(paths, it.GetPath())
				}
			}
			if b := d.GetTrustBundle(); b != nil {
				if len(b.GetNames()) < 1 || len(b.GetNames()) > 8 {
					t.Errorf("trust_bundle needs 1 to 8 names")
				}
				paths = append(paths, b.GetPath())
			}
			for _, p := range paths {
				if p == "" || len(p) > 255 || strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") ||
					strings.Contains(p, "//") || strings.Contains(p, "..") || strings.Contains(p, "/./") {
					t.Errorf("projected path %q is not a clean relative path", p)
				}
				if seen[p] {
					t.Errorf("projected path %q is used twice", p)
				}
				seen[p] = true
			}
		}
		if meta > 1 {
			t.Errorf("at most one actor_metadata entry")
		}
	}
	for _, c := range tpl.GetContainers() {
		if len(validation.IsDNS1123Label(c.GetName())) != 0 {
			t.Errorf("container name %q is not a DNS label", c.GetName())
		}
		if !regexp.MustCompile(`@sha256:[0-9a-f]{64}$`).MatchString(c.GetImage()) || len(c.GetImage()) > 512 {
			t.Errorf("image %q is not pinned by digest", c.GetImage())
		}
		if len(c.GetEnv()) > 32 {
			t.Errorf("more than 32 env vars")
		}
		names := map[string]bool{}
		for _, e := range c.GetEnv() {
			if names[e.GetName()] || !regexp.MustCompile(`^[ -<>-~]+$`).MatchString(e.GetName()) || len(e.GetName()) > 256 {
				t.Errorf("bad or repeated env name %q", e.GetName())
			}
			names[e.GetName()] = true
		}
		mounts := map[string]bool{}
		for _, m := range c.GetVolumeMounts() {
			if !volumes[m.GetName()] {
				t.Errorf("mount %q has no volume", m.GetName())
			}
			p := m.GetMountPath()
			if !strings.HasPrefix(p, "/") || p == "/" || strings.HasSuffix(p, "/") || strings.Contains(p, ":") ||
				p == "/dev" || strings.HasPrefix(p, "/proc") || strings.HasPrefix(p, "/sys") {
				t.Errorf("bad mount path %q", p)
			}
			if mounts[p] {
				t.Errorf("mount path %q is used twice", p)
			}
			mounts[p] = true
		}
		if len(c.GetCommand()) > 64 || len(c.GetArgs()) > 64 {
			t.Errorf("too many command words")
		}
	}
	if tpl.GetGoldenEgressPolicy() != nil {
		t.Errorf("golden_egress_policy must stay unset when golden snapshots are off")
	}
}

func TestTemplateNameStable(t *testing.T) {
	t.Parallel()
	re := regexp.MustCompile(`^pergent-review-[0-9a-f]{10}$`)
	a := Template(KindReview, testImage, testResources("2Gi"), "https://pergent.example.com")
	b := Template(KindReview, testImage, testResources("2Gi"), "https://pergent.example.com")
	if a.GetMetadata().GetName() != b.GetMetadata().GetName() {
		t.Fatalf("same inputs gave different names: %q, %q", a.GetMetadata().GetName(), b.GetMetadata().GetName())
	}
	if !re.MatchString(a.GetMetadata().GetName()) {
		t.Fatalf("name %q does not match %s", a.GetMetadata().GetName(), re)
	}
	big := Template(KindReview, testImage, testResources("4Gi"), "https://pergent.example.com")
	if big.GetMetadata().GetName() == a.GetMetadata().GetName() {
		t.Errorf("2Gi and 4Gi gave the same name %q", big.GetMetadata().GetName())
	}
	other := Template(KindReview, testImage, testResources("2Gi"), "https://other.example.com")
	if other.GetMetadata().GetName() == a.GetMetadata().GetName() {
		t.Errorf("a new callback URL must give a new template")
	}
	sec := Template(KindSecurity, testImage, testResources("2Gi"), "https://pergent.example.com")
	if !strings.HasPrefix(sec.GetMetadata().GetName(), "pergent-security-") {
		t.Errorf("security name = %q", sec.GetMetadata().GetName())
	}
	// The name is the hash of the spec without the name: clearing it and
	// hashing again must give the same suffix.
	if got := templateHash(a); !strings.HasSuffix(a.GetMetadata().GetName(), got) {
		t.Errorf("name %q does not end in the spec hash %q", a.GetMetadata().GetName(), got)
	}
}

func TestTemplateEnv(t *testing.T) {
	t.Parallel()
	const ca = "/run/pergent/certs/ca.pem"
	review := Template(KindReview, testImage, testResources("2Gi"), "https://pergent.example.com")
	env := envOf(t, review)
	want := map[string]string{
		"PERGENT_RESULT_TOKEN": Placeholder,
		"OPENCODE_API_KEY":     Placeholder,
		"GIT_TOKEN":            Placeholder,
		"SSL_CERT_FILE":        ca,
		"GIT_SSL_CAINFO":       ca,
		"NODE_EXTRA_CA_CERTS":  ca,
	}
	if len(env) != len(want) {
		t.Errorf("review env = %v", env)
	}
	for k, v := range want {
		if env[k] != v {
			t.Errorf("review env %s = %q, want %q", k, env[k], v)
		}
	}

	sec := Template(KindSecurity, testImage, testResources("2Gi"), "https://pergent.example.com")
	senv := envOf(t, sec)
	if _, ok := senv["GIT_TOKEN"]; ok {
		t.Errorf("a security scan must not get GIT_TOKEN")
	}
	if len(senv) != 5 {
		t.Errorf("security env = %v", senv)
	}
	for _, tpl := range []*ateapi.ActorTemplate{review, sec} {
		for k, v := range envOf(t, tpl) {
			if v != Placeholder && v != ca {
				t.Errorf("env %s = %q: only the placeholder or the CA path may appear", k, v)
			}
		}
		if tpl.GetSnapshotConfig().GetGoldenSnapshotConfig().GetMode() != ateapi.GoldenSnapshotMode_GOLDEN_SNAPSHOT_MODE_DISABLED {
			t.Errorf("golden snapshots must be disabled")
		}
		c := tpl.GetContainers()[0]
		wantCmd := []string{"/usr/local/bin/pergent", "actor-run", "--base-url=https://pergent.example.com"}
		if strings.Join(c.GetCommand(), "\x00") != strings.Join(wantCmd, "\x00") || len(c.GetArgs()) != 0 {
			t.Errorf("command = %q args = %q", c.GetCommand(), c.GetArgs())
		}
		if c.GetImage() != testImage {
			t.Errorf("image = %q", c.GetImage())
		}
		if got := tpl.GetResources().GetLimits().GetCpuMillicores(); got != 2000 {
			t.Errorf("cpu = %d", got)
		}
		if got := tpl.GetResources().GetLimits().GetMemoryBytes(); got != 2<<30 {
			t.Errorf("memory = %d", got)
		}
		checkTemplateLikeSubstrate(t, tpl)
	}
}

func TestTemplateVolumes(t *testing.T) {
	t.Parallel()
	tpl := Template(KindReview, testImage, testResources("2Gi"), "https://pergent.example.com")
	if len(tpl.GetVolumes()) != 1 || len(tpl.GetContainers()[0].GetVolumeMounts()) != 1 {
		t.Fatalf("want one volume and one mount: %v", tpl)
	}
	ds := tpl.GetVolumes()[0].GetSystemInfo().GetDataSources()
	if len(ds) != 2 {
		t.Fatalf("data sources = %v", ds)
	}
	items := ds[0].GetActorMetadata().GetItems()
	if len(items) != 1 || items[0].GetField() != ateapi.ActorMetadataField_ACTOR_METADATA_FIELD_NAME ||
		items[0].GetPath() != "actor/actor-name" {
		t.Errorf("actor name item = %v", items)
	}
	tb := ds[1].GetTrustBundle()
	if strings.Join(tb.GetNames(), ",") != "egress-mitm.ate.dev,system-roots.ate.dev" || tb.GetPath() != "certs/ca.pem" {
		t.Errorf("trust bundle = %v", tb)
	}
	if got := tpl.GetContainers()[0].GetVolumeMounts()[0].GetMountPath(); got != "/run/pergent" {
		t.Errorf("mount path = %q", got)
	}
}

func TestTemplateResourceFallback(t *testing.T) {
	t.Parallel()
	req := func(cpu, mem string) corev1.ResourceList {
		l := corev1.ResourceList{}
		if cpu != "" {
			l[corev1.ResourceCPU] = resource.MustParse(cpu)
		}
		if mem != "" {
			l[corev1.ResourceMemory] = resource.MustParse(mem)
		}
		return l
	}
	// In a Job a request is a minimum and no limit means no maximum. In
	// Substrate the value is a hard limit, so a missing limit becomes the
	// larger of the request and the default Job limit (2 CPU, 4Gi).
	for _, tc := range []struct {
		name     string
		res      corev1.ResourceRequirements
		cpu, mem int64
	}{
		{"nothing set", corev1.ResourceRequirements{}, 2000, 4 << 30},
		{"small cpu request, no limit", corev1.ResourceRequirements{Requests: req("250m", "")}, 2000, 4 << 30},
		{"big cpu request, no limit", corev1.ResourceRequirements{Requests: req("4", "")}, 4000, 4 << 30},
		{"small memory request, no limit", corev1.ResourceRequirements{Requests: req("", "1Gi")}, 2000, 4 << 30},
		{"limit that is set stays", corev1.ResourceRequirements{Requests: req("100m", "1Gi"), Limits: req("500m", "512Mi")}, 500, 512 << 20},
		{"request and memory limit, no cpu limit", corev1.ResourceRequirements{Requests: req("250m", ""), Limits: req("", "2Gi")}, 2000, 2 << 30},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tpl := Template(KindSecurity, testImage, tc.res, "https://pergent.example.com")
			l := tpl.GetResources().GetLimits()
			if l.GetCpuMillicores() != tc.cpu || l.GetMemoryBytes() != tc.mem {
				t.Errorf("limits = %dm, %d bytes; want %dm, %d bytes", l.GetCpuMillicores(), l.GetMemoryBytes(), tc.cpu, tc.mem)
			}
			checkTemplateLikeSubstrate(t, tpl)
		})
	}
}

func TestTemplateDropsCapabilities(t *testing.T) {
	t.Parallel()
	for _, kind := range []Kind{KindReview, KindSecurity} {
		tpl := Template(kind, testImage, testResources("2Gi"), "https://pergent.example.com")
		got := tpl.GetContainers()[0].GetSecurityContext().GetCapabilities()
		if len(got.GetDrop()) != 1 || got.GetDrop()[0] != "ALL" || len(got.GetAdd()) != 0 {
			t.Errorf("%s capabilities = %v", kind, got)
		}
	}
}
