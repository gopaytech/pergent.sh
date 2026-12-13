package substrate

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"google.golang.org/protobuf/proto"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/substrate/ateapi"
)

// Placeholder is the only secret-shaped value an actor holds. The egress
// gateway swaps it for the real value on the way out, for the hosts of the
// run's egress policy only.
const Placeholder = "pergent-substrate-placeholder"

// KeyGitBasic is the key in the run's credential Secret that holds
// base64(user:token) for the git host.
const KeyGitBasic = "git-basic"

// Kind is what a template is for.
type Kind string

const (
	KindReview   Kind = "review"
	KindSecurity Kind = "security"
)

const (
	containerName = "pergent"
	volumeName    = "pergent"
	mountPath     = "/run/pergent"
	// These two paths are relative to the volume. Seen from the actor they
	// are /run/pergent/actor/actor-name and /run/pergent/certs/ca.pem.
	actorNamePath = "actor/actor-name"
	caBundlePath  = "certs/ca.pem"
	caBundleFile  = mountPath + "/" + caBundlePath

	// maxMillicores is the proto limit, less than 1000 cores.
	maxMillicores = 999999
)

// Template builds the actor template for one kind of run. It sets no atespace;
// the caller does. The name is a hash of the spec, so the same inputs give the
// same template and a new image, size or callback URL gives a new one.
// Templates are immutable in Substrate, so a new name is the only way to change one.
func Template(kind Kind, image string, res corev1.ResourceRequirements, callbackURL string) *ateapi.ActorTemplate {
	env := []*ateapi.EnvVar{
		{Name: "PERGENT_RESULT_TOKEN", Value: Placeholder},
		{Name: "OPENCODE_API_KEY", Value: Placeholder},
	}
	if kind == KindReview {
		env = append(env, &ateapi.EnvVar{Name: "GIT_TOKEN", Value: Placeholder})
	}
	env = append(env,
		&ateapi.EnvVar{Name: "SSL_CERT_FILE", Value: caBundleFile},
		&ateapi.EnvVar{Name: "GIT_SSL_CAINFO", Value: caBundleFile},
		&ateapi.EnvVar{Name: "NODE_EXTRA_CA_CERTS", Value: caBundleFile},
	)

	tpl := &ateapi.ActorTemplate{
		Containers: []*ateapi.Container{{
			Name:    containerName,
			Image:   image,
			Command: []string{"/usr/local/bin/pergent", "actor-run", "--base-url=" + callbackURL},
			Env:     env,
			// The Jobs drop every capability (kube lockedDown). The proto
			// can express only this part of their security context.
			SecurityContext: &ateapi.SecurityContext{
				Capabilities: &ateapi.Capabilities{Drop: []string{"ALL"}},
			},
			VolumeMounts: []*ateapi.VolumeMount{
				{Name: volumeName, MountPath: mountPath},
			},
		}},
		Volumes: []*ateapi.Volume{{
			Name: volumeName,
			SystemInfo: &ateapi.SystemInfoVolumeSource{
				DataSources: []*ateapi.SystemInfoDataSource{
					{ActorMetadata: &ateapi.ActorMetadataDataSource{
						Items: []*ateapi.ActorMetadataItem{
							{Field: ateapi.ActorMetadataField_ACTOR_METADATA_FIELD_NAME, Path: actorNamePath},
						},
					}},
					// Both bundles go to one path: Substrate joins them into
					// one file, and a path may be used only once.
					{TrustBundle: &ateapi.TrustBundleDataSource{
						Names: []string{"egress-mitm.ate.dev", "system-roots.ate.dev"},
						Path:  caBundlePath,
					}},
				},
			},
		}},
		// Each actor starts a new process. A restored one would never fetch
		// its own bundle.
		SnapshotConfig: &ateapi.SnapshotConfig{
			GoldenSnapshotConfig: &ateapi.GoldenSnapshotConfig{
				Mode: ateapi.GoldenSnapshotMode_GOLDEN_SNAPSHOT_MODE_DISABLED,
			},
		},
		Resources: &ateapi.ResourceRequirements{Limits: limits(res)},
	}
	tpl.Metadata = &ateapi.ResourceMetadata{Name: fmt.Sprintf("pergent-%s-%s", kind, templateHash(tpl))}
	return tpl
}

// templateHash is the first 10 hex digits of the SHA-256 of the spec, marshalled
// in a fixed order and without its metadata.
func templateHash(tpl *ateapi.ActorTemplate) string {
	spec := proto.Clone(tpl).(*ateapi.ActorTemplate)
	spec.Metadata = nil
	b, err := proto.MarshalOptions{Deterministic: true}.Marshal(spec)
	if err != nil {
		// A template built here holds plain strings and numbers only.
		panic("substrate: marshal template: " + err.Error())
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])[:10]
}

// limits turns the Job's resources into the 2 limits Substrate needs. A limit
// that is set is used as it is. In a Job a request is only a minimum and no
// limit means no maximum; in Substrate the value is a hard limit. So a missing
// limit becomes the larger of the request and the default Job limit.
func limits(res corev1.ResourceRequirements) *ateapi.Resources {
	def := config.DefaultJobLimits()
	quantity := func(name corev1.ResourceName) resource.Quantity {
		if q, ok := res.Limits[name]; ok && !q.IsZero() {
			return q
		}
		q := def[name]
		if r := res.Requests[name]; r.Cmp(q) > 0 {
			q = r
		}
		return q
	}
	cpu := quantity(corev1.ResourceCPU)
	mem := quantity(corev1.ResourceMemory)
	millicores := cpu.MilliValue()
	if millicores > maxMillicores {
		millicores = maxMillicores
	}
	return &ateapi.Resources{CpuMillicores: millicores, MemoryBytes: mem.Value()}
}
