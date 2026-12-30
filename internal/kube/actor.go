package kube

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
)

// This file holds what pergent and the checkout are given in a review or a
// security scan: arguments, environment, mounted files and downloads. A Job
// (BuildJob, BuildSecurityJob) and a run on Substrate (ReviewActorSpec,
// SecurityActorSpec) are both built from it, so the two can't differ by
// accident.

const (
	inputsMount = "/in"
	filesMount  = "/files"

	// actorCheckoutDir is the folder the checkout script starts in: the review
	// image's own work folder, where the Job's checkout container starts too.
	actorCheckoutDir = "/workspace"

	// MountConfigMap and MountFiles name the object an ActorMount reads: the
	// inputs ConfigMap (InputsName) or the files Secret (FilesName).
	MountConfigMap = "configmap"
	MountFiles     = "files"
)

// ActorSpec is what a run on Substrate needs to do the work of a Job. It is
// stored as JSON next to the run's inputs. It holds no secret: what a Job
// reads from a Secret is left out, because an actor holds placeholders for it.
type ActorSpec struct {
	// Args are the arguments of pergent.
	Args []string          `json:"args"`
	Env  map[string]string `json:"env"`
	// Checkout is nil for a security scan, which downloads its source.
	Checkout  *ActorCheckout  `json:"checkout"`
	Mounts    []ActorMount    `json:"mounts"`
	Downloads []ActorDownload `json:"downloads"`
}

// ActorCheckout is the script that fills the work folder before pergent runs.
type ActorCheckout struct {
	Script string            `json:"script"`
	Env    map[string]string `json:"env"`
	Dir    string            `json:"dir"`
}

// ActorMount is a file at Path, with the content of Key in Object
// (MountConfigMap or MountFiles). It names the content and never holds it.
type ActorMount struct {
	Path   string `json:"path"`
	Object string `json:"object"`
	Key    string `json:"key"`
}

// ActorDownload is a file the actor downloads from pergent.sh before it starts.
// The run goes on without an Optional one when the download fails.
type ActorDownload struct {
	URL      string `json:"url"`
	Path     string `json:"path"`
	Optional bool   `json:"optional,omitempty"`
}

// ReviewActorSpec is the spec of a review, a reviewer, a judge or an API
// review: what the containers of BuildJob(p) get, without the secrets.
func ReviewActorSpec(p JobParams) ActorSpec {
	p = forJudge(p)
	script, checkoutEnv := checkoutStep(p)
	spec := ActorSpec{
		Args:     reviewArgs(p),
		Env:      plainEnv(reviewEnv(p)),
		Checkout: &ActorCheckout{Script: script, Env: plainEnv(checkoutEnv), Dir: actorCheckoutDir},
	}
	for _, it := range inputItems(p) {
		spec.Mounts = append(spec.Mounts, ActorMount{Path: inputsMount + "/" + it.Path, Object: MountConfigMap, Key: it.Key})
	}
	if p.Import != nil {
		spec.Mounts = append(spec.Mounts, ActorMount{Path: filesMount + "/" + keyImport, Object: MountFiles, Key: keyImport})
	}
	if hasGraph(p) {
		// Optional, as in the Job: a review with no graph is still a review.
		spec.Downloads = append(spec.Downloads, ActorDownload{URL: p.GraphURL, Path: GraphFile, Optional: true})
	}
	if p.Judge != nil {
		// Never optional: a lost result must not turn into a pass.
		base := strings.TrimRight(p.Judge.BaseURL, "/")
		for _, n := range p.Judge.Reviewers {
			spec.Downloads = append(spec.Downloads, ActorDownload{URL: base + "/" + strconv.Itoa(n), Path: reviewerFile(n)})
		}
	}
	return spec
}

// SecurityActorSpec is the spec of a security scan: what the container of
// BuildSecurityJob(p) gets, without the secrets and without the proxy. The
// egress gateway is an actor's only way out. The prior scan's file is in the
// files Secret (BuildSecurityFilesSecret).
func SecurityActorSpec(p SecurityJobParams) ActorSpec {
	spec := ActorSpec{Args: securityArgs(p), Env: plainEnv(securityEnv(p))}
	if len(p.Prior) > 0 {
		spec.Mounts = []ActorMount{{Path: securityPriorFile, Object: MountFiles, Key: keySecurityPrior}}
	}
	return spec
}

// urlUserInfo finds a URL with a user name or a password in it.
var urlUserInfo = regexp.MustCompile(`://[^/?#\s]*@`)

// plainEnv is env as a map, without a variable that reads a Secret. A variable
// with a URL that has user info in it is dropped too, so a password can't get
// into the spec. The drop is silent and the run would lack the variable, so the
// launch must refuse such a URL first (substrate.EgressRules does, for every
// URL the run uses).
func plainEnv(env []corev1.EnvVar) map[string]string {
	m := make(map[string]string, len(env))
	for _, e := range env {
		if e.ValueFrom != nil {
			continue
		}
		if urlUserInfo.MatchString(e.Value) {
			continue
		}
		m[e.Name] = e.Value
	}
	return m
}

// CloneURLs are the repositories the checkout of BuildJob(p) clones: the
// change's own, then the linked ones. It is nil for an API review.
func CloneURLs(p JobParams) []string {
	if p.Import != nil {
		return nil
	}
	urls := []string{p.RepoURL}
	for _, c := range forJudge(p).LinkedClones {
		urls = append(urls, c.CloneURL)
	}
	return urls
}

// JobDeadline is how long the run of BuildJob(p) may take in all.
func JobDeadline(p JobParams) time.Duration { return deadline(forJudge(p)) }

// present says which inputs a review has.
type present struct {
	instructions, previous, carried, dismissals, description, linked, ci, security, knowledge, rules bool
}

func presentInputs(p JobParams) present {
	if p.Inputs == nil {
		return present{}
	}
	return present{
		instructions: len(p.Inputs.Instructions) > 0,
		previous:     len(p.Inputs.Previous) > 0,
		carried:      len(p.Inputs.Carried) > 0,
		dismissals:   len(p.Inputs.Dismissals) > 0,
		description:  len(p.Inputs.Description) > 0,
		linked:       len(p.Inputs.Linked) > 0,
		ci:           len(p.Inputs.CIResults) > 0,
		security:     len(p.Inputs.SecurityFindings) > 0,
		knowledge:    len(p.Inputs.KnowledgeBase) > 0,
		rules:        len(p.Inputs.Rules) > 0,
	}
}

func hasGraph(p JobParams) bool { return p.GraphURL != "" && p.GraphImage != "" }

// reviewArgs are pergent's arguments in a review. p went through forJudge.
func reviewArgs(p JobParams) []string {
	in := presentInputs(p)
	args := []string{
		"agent",
		"--repo-path=/work/repo",
		"--base=" + p.BaseSHA,
		"--head=" + p.HeadSHA,
		"--skills-dir=/in/skills",
	}
	if in.instructions {
		args = append(args, "--instructions=/in/instructions.md")
	}
	if in.previous {
		args = append(args, "--previous=/in/previous.json")
	}
	if in.carried {
		args = append(args, "--carried=/in/carried.json")
	}
	if p.SkipSkillVerify {
		args = append(args, "--no-skill-verify")
	}
	if p.Judge != nil {
		args = append(args, judgeArgs(p.Judge)...)
	}
	return append(args,
		"--scrub-instructions",
		"--timeout="+p.Timeout.String(),
		"--concurrency="+strconv.Itoa(p.Concurrency),
		"--max-turns="+strconv.Itoa(p.MaxTurns),
		"--max-comment-size="+strconv.Itoa(commentLimit(p.MaxCommentSize)),
		"--result-url="+p.ResultURL,
	)
}

// reviewEnv is pergent's environment in a review. p went through forJudge.
func reviewEnv(p JobParams) []corev1.EnvVar {
	in := presentInputs(p)
	env := []corev1.EnvVar{
		{Name: "OPENCODE_PROVIDER", Value: p.LLM.Provider},
		{Name: "OPENCODE_MODEL", Value: p.LLM.Model},
	}
	if p.LLM.BaseURL != "" {
		env = append(env, corev1.EnvVar{Name: "OPENCODE_BASE_URL", Value: p.LLM.BaseURL})
	}
	env = append(env, windowEnv(p.LLM, p.Image)...)
	env = append(env, compactionEnv(p.LLM, p.Image)...)
	if in.dismissals {
		// An environment variable, not an argument: an older image ignores a
		// variable it doesn't know, but exits 2 on an unknown flag.
		env = append(env, corev1.EnvVar{Name: "PERGENT_DISMISSALS", Value: "/in/dismissals.json"})
	}
	if in.description {
		// An environment variable for the same reason.
		env = append(env, corev1.EnvVar{Name: "PERGENT_CHANGE_DESCRIPTION", Value: "/in/change-description.md"})
	}
	if in.linked {
		// An environment variable for the same reason.
		env = append(env, corev1.EnvVar{Name: "PERGENT_LINKED_REPOS", Value: "/in/linked-repos.json"})
	}
	if in.ci {
		// An environment variable for the same reason.
		env = append(env, corev1.EnvVar{Name: "PERGENT_CI_RESULTS", Value: "/in/ci-results.md"})
	}
	if in.security {
		// An environment variable for the same reason.
		env = append(env, corev1.EnvVar{Name: "PERGENT_SECURITY_FINDINGS", Value: "/in/security-findings.md"})
	}
	if in.knowledge {
		// An environment variable for the same reason.
		env = append(env, corev1.EnvVar{Name: "PERGENT_KNOWLEDGE_BASE", Value: "/in/knowledge-base.md"})
	}
	if hasGraph(p) {
		// An environment variable for the same reason: an older image then
		// reviews without the graph.
		env = append(env, corev1.EnvVar{Name: "PERGENT_GRAPH", Value: GraphFile})
	}
	if p.CheckDeleted {
		// An environment variable for the same reason.
		env = append(env, corev1.EnvVar{Name: "PERGENT_CHECK_DELETED", Value: "true"})
	}
	if in.rules {
		// An environment variable for the same reason: an older image then
		// reviews without the rules, which never block.
		env = append(env, corev1.EnvVar{Name: "PERGENT_RULES", Value: "/in/rules.json"})
	}
	switch {
	case len(p.BuiltInRules) > 0:
		// Environment variables for the same reason.
		env = append(env, corev1.EnvVar{Name: "PERGENT_BUILT_IN_RULES", Value: strings.Join(p.BuiltInRules, ",")})
	case p.NoBuiltInRules:
		env = append(env, corev1.EnvVar{Name: "PERGENT_NO_BUILT_IN_RULES", Value: "true"})
	}
	if p.Judge == nil || !p.Judge.NoJudge {
		// --no-judge runs no model, so the Job then gets no LLM key.
		env = append(env, secretEnv("OPENCODE_API_KEY", secretsName(p), keyLLMKey))
	}
	return append(env, secretEnv("PERGENT_RESULT_TOKEN", secretsName(p), keyResultToken))
}

// inputItems are the files of the inputs ConfigMap (BuildConfigMap), with
// their paths under inputsMount. p went through forJudge.
func inputItems(p JobParams) []corev1.KeyToPath {
	in := presentInputs(p)
	// ConfigMap keys can't contain "/", so items put each skill under skills/.
	var items []corev1.KeyToPath
	for i, n := range skillNames(p.Inputs) {
		items = append(items, corev1.KeyToPath{Key: skillKey(i), Path: "skills/" + n + ".md"})
	}
	if in.instructions {
		items = append(items, corev1.KeyToPath{Key: "instructions.md", Path: "instructions.md"})
	}
	if in.previous {
		items = append(items, corev1.KeyToPath{Key: "previous.json", Path: "previous.json"})
	}
	if in.carried {
		items = append(items, corev1.KeyToPath{Key: "carried.json", Path: "carried.json"})
	}
	if in.dismissals {
		items = append(items, corev1.KeyToPath{Key: "dismissals.json", Path: "dismissals.json"})
	}
	if in.description {
		items = append(items, corev1.KeyToPath{Key: "change-description.md", Path: "change-description.md"})
	}

	if in.linked {
		items = append(items, corev1.KeyToPath{Key: "linked-repos.json", Path: "linked-repos.json"})
	}
	if in.ci {
		items = append(items, corev1.KeyToPath{Key: "ci-results.md", Path: "ci-results.md"})
	}
	if in.security {
		items = append(items, corev1.KeyToPath{Key: "security-findings.md", Path: "security-findings.md"})
	}
	if in.knowledge {
		items = append(items, corev1.KeyToPath{Key: "knowledge-base.md", Path: "knowledge-base.md"})
	}
	if in.rules {
		items = append(items, corev1.KeyToPath{Key: "rules.json", Path: "rules.json"})
	}

	if p.Judge != nil {
		// Every judge Job has the file, with --no-judge too: a flag, not an
		// env var, because pergent has no env for it.
		items = append(items, corev1.KeyToPath{Key: keyMRDismissals, Path: keyMRDismissals})
	}
	return items
}

// checkoutStep is the checkout script and its environment. p went through
// forJudge.
func checkoutStep(p JobParams) (script string, env []corev1.EnvVar) {
	script = checkoutScript
	env = []corev1.EnvVar{
		{Name: "REPO_URL", Value: p.RepoURL},
		{Name: "MR_REF", Value: p.ChangeRef},
		{Name: "TARGET_BRANCH", Value: p.TargetBranch},
		{Name: "BASE_SHA", Value: p.BaseSHA},
		{Name: "HEAD_SHA", Value: p.HeadSHA},
		{Name: "GIT_USERNAME", Value: p.GitUsername},
		secretEnv("GIT_TOKEN", secretsName(p), keyGitToken),
	}
	if p.Import != nil {
		// No clone and no token: the commits are built from the mounted stream.
		script = apiCheckoutScript
		env = []corev1.EnvVar{
			{Name: "BASE_SHA", Value: p.BaseSHA},
			{Name: "HEAD_SHA", Value: p.HeadSHA},
		}
	}
	if len(p.LinkedClones) > 0 {
		lines := make([]string, len(p.LinkedClones))
		for i, c := range p.LinkedClones {
			lines[i] = c.Dir + " " + c.CloneURL
		}
		env = append(env, corev1.EnvVar{Name: "LINKED_CLONES", Value: strings.Join(lines, "\n")})
	}
	return script, env
}

// securityArgs are pergent's arguments in a security scan.
func securityArgs(p SecurityJobParams) []string {
	args := []string{
		"scan",
		"--repo-path=/work/repo",
		"--head=" + p.Commit,
		"--source-url=" + p.SourceURL,
		"--result-url=" + p.ResultURL,
		"--timeout=" + p.Timeout.String(),
	}
	if len(p.Prior) > 0 {
		args = append(args, "--prior="+securityPriorFile)
	}
	if p.MaxSteps != nil {
		args = append(args, "--max-turns="+strconv.Itoa(*p.MaxSteps))
	}
	if p.SubagentMaxSteps != nil {
		args = append(args, "--max-subagent-turns="+strconv.Itoa(*p.SubagentMaxSteps))
	}
	return args
}

// securityEnv is pergent's environment in a security scan, without the proxy
// (securityProxyEnv).
func securityEnv(p SecurityJobParams) []corev1.EnvVar {
	secret := securitySecretName(p)
	env := []corev1.EnvVar{
		{Name: "OPENCODE_PROVIDER", Value: p.LLM.Provider},
		{Name: "OPENCODE_MODEL", Value: p.LLM.Model},
	}
	if p.LLM.BaseURL != "" {
		env = append(env, corev1.EnvVar{Name: "OPENCODE_BASE_URL", Value: p.LLM.BaseURL})
	}
	env = append(env, windowEnv(p.LLM, p.Image)...)
	env = append(env, compactionEnv(p.LLM, p.Image)...)
	env = append(env, categoriesEnv(p.Categories, p.Image)...)
	env = append(env,
		secretEnv("OPENCODE_API_KEY", secret, keyLLMKey),
		secretEnv("PERGENT_RESULT_TOKEN", secret, keyResultToken),
		corev1.EnvVar{Name: "PERGENT_SCAN_SOURCE_URL", Value: p.SourceURL},
		// The user has no home folder in the image: give it a place to write.
		corev1.EnvVar{Name: "HOME", Value: "/work"},
		// pergent's work folders go to the temporary folder: put it on a
		// volume that has a size limit.
		corev1.EnvVar{Name: "TMPDIR", Value: "/work"},
	)
	// A variable, not a flag: an old pergent ignores it.
	if p.UpdateURL != "" {
		env = append(env, corev1.EnvVar{Name: "PERGENT_SCAN_UPDATE_URL", Value: p.UpdateURL})
	}
	if p.TokenBudget != nil {
		env = append(env, corev1.EnvVar{Name: "PERGENT_TOKEN_BUDGET", Value: strconv.FormatInt(*p.TokenBudget, 10)})
	}
	return env
}

// securityProxyEnv is the proxy of a scan that runs as a Job.
func securityProxyEnv(p SecurityJobParams) []corev1.EnvVar {
	if p.Proxy == "" {
		return nil
	}
	host := callbackHost(p.ResultURL)
	return []corev1.EnvVar{
		{Name: "HTTP_PROXY", Value: p.Proxy},
		{Name: "HTTPS_PROXY", Value: p.Proxy},
		{Name: "http_proxy", Value: p.Proxy},
		{Name: "https_proxy", Value: p.Proxy},
		{Name: "NO_PROXY", Value: host},
		{Name: "no_proxy", Value: host},
		{Name: "PERGENT_SCAN_KEEP_PROXY", Value: "true"},
	}
}
