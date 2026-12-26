// Package instances is the set of GitLab and GitHub instances pergent.sh
// reviews: those in the config file, whose secrets are env vars, and those
// added in the dashboard, kept in the database with their secrets sealed.
// The registry tells the rest of the code which instances exist and what
// their secrets are; connecting to them is the caller's.
package instances

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gopaytech/pergent.sh/internal/config"
	"github.com/gopaytech/pergent.sh/internal/secretbox"
	"github.com/gopaytech/pergent.sh/internal/store"
	"github.com/gopaytech/pergent.sh/internal/toolcall"
)

// The names of an instance's secrets, as stored (instance_secrets.field).
const (
	FieldReviewToken       = "review_token"
	FieldApproveToken      = "approve_token"
	FieldWebhookSecret     = "webhook_secret"
	FieldOAuthClientSecret = "oauth_client_secret"
	FieldReviewAppKey      = "review_app_key"
	FieldApproveAppKey     = "approve_app_key"
)

// Source tells where an instance is set up.
type Source string

const (
	SourceConfig    Source = "config"
	SourceDashboard Source = "dashboard"
	// SourceTeam is a model entry of a team (store.TeamModel). Instances
	// never have it.
	SourceTeam Source = "team"
)

// Instance is one GitLab or GitHub instance, whichever source it comes from.
// Exactly one of GitLab and GitHub is set, by Platform. For an instance of
// the dashboard the *_env fields are empty, and GitHub's approver follows
// the row: an approve App ID of 0 is a bot user's token, the review App's own
// ID is the review App approving (ApproveWithReviewApp), another ID an App.
// GitLab's follows the row's ApproveWithReviewBot.
type Instance struct {
	Name     string
	Platform string // config.PlatformGitLab or config.PlatformGitHub
	Source   Source
	// Removing is set while the dashboard takes the instance out.
	Removing bool
	GitLab   *config.Instance
	GitHub   *config.GitHubInstance
	// OAuthClientID is the OAuth application used to sign in with the
	// instance; empty means nobody signs in through it. For a config
	// instance it is read from the env var the config names.
	OAuthClientID string
	// TrustedAuthorsOnly is the default of the instance's repositories:
	// config.TrustFollowVisibility, config.TrustOn or config.TrustOff,
	// never empty.
	TrustedAuthorsOnly string
	// MonthlyTokenQuota is the instance's token budget per UTC calendar
	// month (nil: none). The registry never shares it with its source.
	MonthlyTokenQuota *int64
	// TeamsMayOnboard is set when a team's maintainers may onboard
	// repositories of the instance and claim them; off, only admins onboard.
	TeamsMayOnboard bool
}

// HasOAuth reports whether people can sign in to the dashboard through the
// instance. A config instance is set up for it by naming both env vars; a
// dashboard one by holding a client ID.
func (i Instance) HasOAuth() bool {
	if i.Source == SourceConfig {
		switch {
		case i.GitLab != nil:
			return i.GitLab.HasOAuth()
		case i.GitHub != nil:
			return i.GitHub.HasOAuth()
		}
		return false
	}
	return i.OAuthClientID != ""
}

// Secrets holds an instance's secrets, in the clear. Which are set depends
// on the platform and how the instance approves.
type Secrets struct {
	ReviewToken       string // GitLab review bot token
	ApproveToken      string // GitLab approve bot token; GitHub approve bot user's token
	WebhookSecret     string
	OAuthClientSecret string
	ReviewAppKey      string // GitHub review App private key
	ApproveAppKey     string // GitHub approve App private key
}

// Fields returns the secrets that are set, by Field* name.
func (s Secrets) Fields() map[string]string {
	out := map[string]string{}
	for field, v := range map[string]string{
		FieldReviewToken: s.ReviewToken, FieldApproveToken: s.ApproveToken, FieldWebhookSecret: s.WebhookSecret,
		FieldOAuthClientSecret: s.OAuthClientSecret, FieldReviewAppKey: s.ReviewAppKey, FieldApproveAppKey: s.ApproveAppKey,
	} {
		if v != "" {
			out[field] = v
		}
	}
	return out
}

// Registry holds the instances of the config and of the dashboard. The
// config's never change; the dashboard's change with Load, which reads them
// from the store, and with Put, Remove and the Set methods, which the caller
// calls after writing the store. It is safe for concurrent use.
type Registry struct {
	cfg *config.Config
	st  *store.Store
	box *secretbox.Box

	mu   sync.RWMutex
	dash map[string]Instance

	// list reads the dashboard's instances; nil without a store. It is a
	// field only so that a test can stop a load in the middle.
	list func(context.Context) ([]store.InstanceRow, error)
	// instLoadMu is held by Load from the read to the swap, and by every
	// change of one instance. The caller of a change wrote the store first:
	// either the load began after that write and has it, or the change comes
	// after the load and is put on top. Readers take only mu, so they never
	// wait for a load. It is taken before mu.
	instLoadMu sync.Mutex

	// llm is the list of models set in the dashboard (the store's entries,
	// their keys opened); llmSeen is every key held since start, for
	// redaction.
	llmMu   sync.RWMutex
	llm     []llmEntry
	llmSeen []string
	// team is every team's entries (store.TeamModel), their keys opened.
	team []Model

	// loadMu serialises LoadLLM from the read to the swap, so a slow read
	// that began before a change can't replace the list a later read set.
	loadMu sync.Mutex
	// teamLoadMu does the same for LoadTeamModels.
	teamLoadMu sync.Mutex
	// unopened and teamUnopened are the stored keys the last load couldn't
	// open, by entry ID, each with its sealed value, so that a key is warned
	// about once and not at every load. loadMu guards the first, teamLoadMu
	// the second.
	unopened, teamUnopened map[string]string

	log *slog.Logger // nil: slog.Default()
}

// llmEntry is an entry of the store's list with its key opened. Model.Key is
// "" when the entry has none or it can't be opened.
type llmEntry struct {
	Model
	updatedAt time.Time
}

// New returns a Registry over cfg and, for the dashboard's instances and
// their secrets, st and box. A nil st leaves it with the config's instances
// alone; box is only needed to open secrets.
func New(cfg *config.Config, st *store.Store, box *secretbox.Box) *Registry {
	r := &Registry{cfg: cfg, st: st, box: box, dash: map[string]Instance{}}
	if st != nil {
		r.list = st.Instances
	}
	return r
}

// SetLog sets where the registry logs what it can't act on, such as a stored
// secret that can't be opened. It is not safe to call while the registry is
// in use.
func (r *Registry) SetLog(log *slog.Logger) { r.log = log }

func (r *Registry) logger() *slog.Logger {
	if r.log == nil {
		return slog.Default()
	}
	return r.log
}

// Load reads the dashboard's instances from the store, replacing those
// held. An instance of the same name in the config file is an error: config
// wins, and the two can't both be there.
func (r *Registry) Load(ctx context.Context) error {
	if r.list == nil {
		return nil
	}
	r.instLoadMu.Lock()
	defer r.instLoadMu.Unlock()
	rows, err := r.list(ctx)
	if err != nil {
		return fmt.Errorf("list instances: %w", err)
	}
	dash := make(map[string]Instance, len(rows))
	for _, row := range rows {
		if _, ok := r.config(row.Name); ok {
			return fmt.Errorf("instance %q is in both the config file and the dashboard", row.Name)
		}
		dash[row.Name] = FromRow(row)
	}
	r.mu.Lock()
	r.dash = dash
	r.mu.Unlock()
	return nil
}

// Get returns the instance called name.
func (r *Registry) Get(name string) (Instance, bool) {
	if inst, ok := r.config(name); ok {
		return inst, true
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	inst, ok := r.dash[name]
	return inst, ok
}

// Platform reports the platform of the instance called name:
// config.PlatformGitLab or config.PlatformGitHub.
func (r *Registry) Platform(name string) (string, bool) {
	inst, ok := r.Get(name)
	return inst.Platform, ok
}

// All returns every instance: the config's first, then the dashboard's,
// each by name.
func (r *Registry) All() []Instance {
	var out []Instance
	for _, inst := range r.cfg.GitLab {
		out = append(out, r.fromGitLab(inst))
	}
	for _, inst := range r.cfg.GitHub {
		out = append(out, r.fromGitHub(inst))
	}
	byName := func(a, b Instance) int { return strings.Compare(a.Name, b.Name) }
	slices.SortFunc(out, byName)

	r.mu.RLock()
	dash := slices.Collect(maps.Values(r.dash))
	r.mu.RUnlock()
	slices.SortFunc(dash, byName)
	return append(out, dash...)
}

// Put adds or replaces an instance of the dashboard, after it was written to
// the store.
func (r *Registry) Put(inst Instance) {
	r.instLoadMu.Lock()
	defer r.instLoadMu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.dash[inst.Name] = inst
}

// SetRemoving marks the instance of the dashboard called name as being
// removed, in place, and returns it; ok is false when there is none. A change
// made at the same time (SetOAuthClientID) never clears it.
func (r *Registry) SetRemoving(name string) (Instance, bool) {
	return r.change(name, func(inst *Instance) { inst.Removing = true })
}

// SetTrustMode sets the trusted-authors mode of the instance of the dashboard
// called name, in place, and returns it; ok is false when there is none.
func (r *Registry) SetTrustMode(name, mode string) (Instance, bool) {
	return r.change(name, func(inst *Instance) { inst.TrustedAuthorsOnly = trustMode(mode) })
}

// SetTeamsMayOnboard sets the teams-may-onboard switch of the instance of the
// dashboard called name, in place, and returns it; ok is false when there is
// none.
func (r *Registry) SetTeamsMayOnboard(name string, on bool) (Instance, bool) {
	return r.change(name, func(inst *Instance) { inst.TeamsMayOnboard = on })
}

// SetTokenQuota sets the monthly token quota of the instance of the dashboard
// called name, in place (nil clears it), and returns it; ok is false when
// there is none.
func (r *Registry) SetTokenQuota(name string, quota *int64) (Instance, bool) {
	return r.change(name, func(inst *Instance) { inst.MonthlyTokenQuota = cloneQuota(quota) })
}

// SetOAuthClientID sets the OAuth client ID of the instance of the dashboard
// called name, in place, and returns it; ok is false when there is none.
func (r *Registry) SetOAuthClientID(name, clientID string) (Instance, bool) {
	return r.change(name, func(inst *Instance) { inst.OAuthClientID = clientID })
}

func (r *Registry) change(name string, f func(*Instance)) (Instance, bool) {
	r.instLoadMu.Lock()
	defer r.instLoadMu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	inst, ok := r.dash[name]
	if !ok {
		return Instance{}, false
	}
	f(&inst)
	r.dash[name] = inst
	return inst, true
}

// Remove forgets an instance of the dashboard, after it was deleted from the
// store.
func (r *Registry) Remove(name string) {
	r.instLoadMu.Lock()
	defer r.instLoadMu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.dash, name)
}

// config returns the config file's instance called name.
func (r *Registry) config(name string) (Instance, bool) {
	if inst, ok := r.cfg.Instance(name); ok {
		return r.fromGitLab(inst), true
	}
	if inst, ok := r.cfg.GitHubInstance(name); ok {
		return r.fromGitHub(inst), true
	}
	return Instance{}, false
}

func (r *Registry) fromGitLab(inst config.Instance) Instance {
	return Instance{Name: inst.Name, Platform: config.PlatformGitLab, Source: SourceConfig,
		GitLab: &inst, OAuthClientID: envValue(inst.OAuthClientIDEnv), TrustedAuthorsOnly: trustMode(inst.TrustedAuthorsOnly),
		MonthlyTokenQuota: cloneQuota(inst.MonthlyTokenQuota), TeamsMayOnboard: inst.TeamsMayOnboard}
}

func (r *Registry) fromGitHub(inst config.GitHubInstance) Instance {
	return Instance{Name: inst.Name, Platform: config.PlatformGitHub, Source: SourceConfig,
		GitHub: &inst, OAuthClientID: envValue(inst.OAuthClientIDEnv), TrustedAuthorsOnly: trustMode(inst.TrustedAuthorsOnly),
		MonthlyTokenQuota: cloneQuota(inst.MonthlyTokenQuota), TeamsMayOnboard: inst.TeamsMayOnboard}
}

// trustMode is m, or config.TrustFollowVisibility when m is empty.
func trustMode(m string) string {
	if m == "" {
		return config.TrustFollowVisibility
	}
	return m
}

// cloneQuota is a copy of q, so no two holders share the number.
func cloneQuota(q *int64) *int64 {
	if q == nil {
		return nil
	}
	v := *q
	return &v
}

func envValue(name string) string {
	if name == "" {
		return ""
	}
	return os.Getenv(name)
}

// FromRow is the instance of the dashboard a store row describes.
func FromRow(row store.InstanceRow) Instance {
	inst := Instance{Name: row.Name, Platform: row.Platform, Source: SourceDashboard,
		Removing: row.Removing, OAuthClientID: row.OAuthClientID, TrustedAuthorsOnly: trustMode(row.TrustedAuthorsOnly),
		MonthlyTokenQuota: cloneQuota(row.MonthlyTokenQuota), TeamsMayOnboard: row.TeamsMayOnboard}
	if row.Platform == config.PlatformGitHub {
		gh := &config.GitHubInstance{Name: row.Name, APIURL: row.APIURL, ReviewApp: config.App{AppID: row.ReviewAppID}}
		switch {
		case row.ApproveAppID > 0 && row.ApproveAppID == row.ReviewAppID:
			gh.ApproveWithReviewApp = true
		case row.ApproveAppID != 0:
			gh.ApproveApp = &config.App{AppID: row.ApproveAppID}
		}
		inst.GitHub = gh
	} else {
		inst.GitLab = &config.Instance{Name: row.Name, URL: row.URL, ApproveWithReviewBot: row.ApproveWithReviewBot}
	}
	return inst
}

// Secrets returns the secrets of the instance called name. A config
// instance's come from the env vars the config names: one unset is an
// error naming it (the OAuth client secret is read only with the dashboard
// on). A dashboard instance's are opened from the store; a value that
// can't be opened, because PERGENT_SH_SECRET_KEY changed, is left empty and
// its field returned in unopened: it counts as not set.
func (r *Registry) Secrets(ctx context.Context, name string) (s Secrets, unopened []string, err error) {
	inst, ok := r.Get(name)
	if !ok {
		return Secrets{}, nil, fmt.Errorf("no instance %q", name)
	}
	if inst.Source == SourceConfig {
		s, err = r.configSecrets(inst)
		return s, nil, err
	}
	if r.st == nil || r.box == nil {
		return Secrets{}, nil, fmt.Errorf("instance %q: no store to read its secrets from", name)
	}
	sealed, err := r.st.InstanceSecrets(ctx, name)
	if err != nil {
		return Secrets{}, nil, fmt.Errorf("read the secrets of instance %q: %w", name, err)
	}
	for _, field := range slices.Sorted(maps.Keys(sealed)) {
		plain, err := r.box.Open(sealed[field].Value)
		if err != nil {
			unopened = append(unopened, field)
			continue
		}
		v := string(plain)
		switch field {
		case FieldReviewToken:
			s.ReviewToken = v
		case FieldApproveToken:
			s.ApproveToken = v
		case FieldWebhookSecret:
			s.WebhookSecret = v
		case FieldOAuthClientSecret:
			s.OAuthClientSecret = v
		case FieldReviewAppKey:
			s.ReviewAppKey = v
		case FieldApproveAppKey:
			s.ApproveAppKey = v
		}
	}
	return s, unopened, nil
}

// HeldSecrets returns every secret value pergent.sh holds: each set field of
// every instance's Secrets, every LLM key (LLMKeys), the header value of every
// knowledge source, PERGENT_SH_SECRET_KEY and the password of DATABASE_URL. It
// is what a skill's text is checked against, so no secret enters the library,
// and the check must fail closed: a dashboard instance's secrets that can't be
// read from the store, or can't be opened, are an error and the caller must
// refuse what it was checking. A config instance's secrets are its env vars,
// read one by one: one that is unset holds nothing.
func (r *Registry) HeldSecrets(ctx context.Context) ([]string, error) {
	var out []string
	for _, inst := range r.All() {
		if inst.Source == SourceConfig {
			out = append(out, configSecretValues(inst, r.cfg.DashboardEnabled())...)
			continue
		}
		s, unopened, err := r.Secrets(ctx, inst.Name)
		if err != nil {
			return nil, fmt.Errorf("held secrets: %w", err)
		}
		if len(unopened) > 0 {
			return nil, fmt.Errorf("held secrets: instance %q: %d stored secrets can't be opened", inst.Name, len(unopened))
		}
		out = slices.AppendSeq(out, maps.Values(s.Fields()))
	}
	out = append(out, r.LLMKeys()...)
	signIn, err := r.signInSecrets(ctx)
	if err != nil {
		return nil, fmt.Errorf("held secrets: %w", err)
	}
	out = append(out, signIn...)
	headers, err := r.knowledgeSecrets(ctx)
	if err != nil {
		return nil, fmt.Errorf("held secrets: %w", err)
	}
	out = append(out, headers...)
	out = append(out, envValue("PERGENT_SH_SECRET_KEY"))
	out = append(out, databasePasswords(envValue("DATABASE_URL"))...)
	out = slices.DeleteFunc(out, func(v string) bool { return v == "" })
	slices.Sort(out)
	return slices.Compact(out), nil
}

// signInSecrets are the OIDC client secrets pergent.sh holds: the one the
// config names by env var, and the one stored sealed from the dashboard
// (kept even while the config wins: it is still a secret). A stored one
// that can't be read or opened is an error, so the caller fails closed.
func (r *Registry) signInSecrets(ctx context.Context) ([]string, error) {
	var out []string
	if env := r.cfg.Dashboard.SignIn.ClientSecretEnv; env != "" {
		out = append(out, envValue(env))
	}
	if r.st == nil {
		return out, nil
	}
	row, err := r.st.SignInSettings(ctx)
	if err != nil {
		return nil, fmt.Errorf("sign-in settings: %w", err)
	}
	if len(row.ClientSecretSealed) > 0 {
		if r.box == nil {
			return nil, errors.New("sign-in client secret can't be opened: no key")
		}
		plain, err := r.box.Open(row.ClientSecretSealed)
		if err != nil {
			return nil, errors.New("sign-in client secret can't be opened")
		}
		out = append(out, string(plain))
	}
	return out, nil
}

// knowledgeSecrets are the header values of the knowledge sources, each also
// with only its part after the first space: of "Bearer <token>" the token is
// the secret. A value that can't be read or opened is an error, so the caller
// fails closed.
func (r *Registry) knowledgeSecrets(ctx context.Context) ([]string, error) {
	if r.st == nil {
		return nil, nil
	}
	headers, err := r.st.KnowledgeHeaders(ctx)
	if err != nil {
		return nil, fmt.Errorf("knowledge sources: %w", err)
	}
	var out []string
	for _, h := range headers {
		if r.box == nil {
			return nil, fmt.Errorf("knowledge source %q: the header value can't be opened: no key", h.Source)
		}
		plain, err := r.box.Open(h.Sealed)
		if err != nil {
			return nil, fmt.Errorf("knowledge source %q: the header value can't be opened", h.Source)
		}
		v := string(plain)
		_, token, _ := strings.Cut(strings.TrimSpace(v), " ")
		out = append(out, v, strings.TrimSpace(token)) // an empty one is removed by the caller
	}
	return out, nil
}

// databasePasswords is the password in the database URL, as typed and as it
// is written in the URL, or nothing when there is none. A URL that can't be
// read adds nothing, and its parse error, which holds the URL, is dropped.
func databasePasswords(dbURL string) []string {
	u, err := url.Parse(dbURL)
	if err != nil || u.User == nil {
		return nil
	}
	pass, ok := u.User.Password()
	if !ok || pass == "" {
		return nil
	}
	out := []string{pass}
	if _, escaped, found := strings.Cut(u.User.String(), ":"); found && escaped != pass {
		out = append(out, escaped)
	}
	return out
}

// configSecretValues are the values of the env vars a config instance names
// for its secrets, those that are set.
func configSecretValues(inst Instance, dashboard bool) []string {
	var envs []string
	switch {
	case inst.GitLab != nil:
		g := inst.GitLab
		envs = []string{g.ReviewTokenEnv, g.ApproveTokenEnv, g.WebhookSecretEnv}
		if dashboard {
			envs = append(envs, g.OAuthClientSecretEnv)
		}
	case inst.GitHub != nil:
		g := inst.GitHub
		envs = []string{g.ReviewApp.PrivateKeyEnv, g.ApproveTokenEnv, g.WebhookSecretEnv}
		if g.ApproveApp != nil {
			envs = append(envs, g.ApproveApp.PrivateKeyEnv)
		}
		if dashboard {
			envs = append(envs, g.OAuthClientSecretEnv)
		}
	}
	var out []string
	for _, env := range envs {
		if v := envValue(env); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func (r *Registry) configSecrets(inst Instance) (Secrets, error) {
	var s Secrets
	var err error
	switch {
	case inst.GitLab != nil:
		s.ReviewToken, s.ApproveToken, s.WebhookSecret, err = inst.GitLab.Secrets()
	case inst.GitHub != nil:
		var approve string
		s.ReviewAppKey, approve, s.WebhookSecret, err = inst.GitHub.Secrets()
		switch inst.GitHub.Approver() {
		case config.ApproverApp:
			s.ApproveAppKey = approve
		case config.ApproverToken:
			s.ApproveToken = approve
		}
	}
	if err != nil {
		return Secrets{}, err
	}
	if r.cfg.DashboardEnabled() && inst.HasOAuth() {
		var oauth func() (string, string, error)
		if inst.GitLab != nil {
			oauth = inst.GitLab.OAuthClient
		} else {
			oauth = inst.GitHub.OAuthClient
		}
		if _, s.OAuthClientSecret, err = oauth(); err != nil {
			return Secrets{}, err
		}
	}
	return s, nil
}

// ConfigModelID is the fixed ID of the entry the config file's llm: block
// supplies; a repository may name it.
const ConfigModelID = store.ConfigModelID

// Model is one entry of the list of models. Key is in the clear and empty
// when the entry has none, its env var is empty or the stored one can't be
// opened. NoKey is a stored entry that needs no key (a model server that
// takes none): it is usable with an empty Key. Default is the entry reviews
// use when a repository names none. Name is what people and the MR comment
// see; TeamsMayUse lets team chains name a global entry; TeamID is the team
// of a team entry, 0 for a global one.
type Model struct {
	ID          string
	Name        string
	LLM         config.LLM
	Key         string
	NoKey       bool
	Default     bool
	Source      Source
	TeamsMayUse bool
	TeamID      int64
}

// Usable reports whether a review may run on the entry: it has a key, or it
// needs none.
func (m Model) Usable() bool { return m.Key != "" || m.NoKey }

// LookupTarget is where a lookup in the knowledge base asks the entry: at the
// address and with the key of a review.
func (m Model) LookupTarget() toolcall.Target {
	return toolcall.Target{Provider: m.LLM.Provider, Model: m.LLM.Model, BaseURL: m.LLM.BaseURL, Key: m.Key, MaxOutput: int(m.LLM.MaxOutput)}
}

// LLMState is the default LLM as the dashboard shows it. Source is
// SourceConfig when the config file has an llm: block (then the dashboard
// can't change it) and SourceDashboard otherwise, even when nothing is set
// yet. KeySet is false when the key is missing, the env var empty or the
// stored key can't be opened. NoKey is a default that needs no key.
// UpdatedAt is when the dashboard last saved the entry; zero for the
// config's.
type LLMState struct {
	Source    Source
	LLM       config.LLM
	KeySet    bool
	NoKey     bool
	UpdatedAt time.Time
}

// Models returns every entry of the list: the config's llm: block first when
// it has one, then those of the dashboard, oldest first. The config's entry
// is the default whenever it exists. Entries without a usable key are in the
// list, with an empty Key.
func (r *Registry) Models() []Model {
	var out []Model
	if m, ok := r.configModel(); ok {
		out = append(out, m)
	}
	r.llmMu.RLock()
	defer r.llmMu.RUnlock()
	for _, e := range r.llm {
		m := e.Model
		m.Default = m.Default && !r.cfg.HasLLM()
		out = append(out, m)
	}
	return out
}

// DefaultModel returns the model a repository that names none runs on: the
// config's entry whenever the config has an llm: block, otherwise the
// dashboard's default. ok is false when there is none or it is not usable
// (Model.Usable).
func (r *Registry) DefaultModel() (Model, bool) {
	m, _ := r.defaultModel()
	return m, m.Usable()
}

// ModelByID returns the entry with that ID. ok is false when there is none
// (ConfigModelID included, once the config has no llm: block) or it is not
// usable (Model.Usable).
func (r *Registry) ModelByID(id string) (Model, bool) {
	for _, m := range r.Models() {
		if m.ID == id {
			return m, m.Usable()
		}
	}
	return Model{}, false
}

// LLM returns the LLM a review uses when its repository names no model: the
// default entry (see DefaultModel), with its key ("" for an entry that needs
// none). ok is false when there is none, or it is not usable. The model and
// the key are read together, so a LoadLLM at the same time can't pair the
// old model with the new key.
func (r *Registry) LLM() (llm config.LLM, key string, source Source, ok bool) {
	st, key := r.llmState()
	if key == "" && !st.NoKey {
		return st.LLM, "", st.Source, false
	}
	return st.LLM, key, st.Source, true
}

// LLMStatus describes the default LLM without its key (see LLMState).
func (r *Registry) LLMStatus() LLMState {
	st, _ := r.llmState()
	return st
}

// llmState is the default LLM and its key, read as one.
func (r *Registry) llmState() (LLMState, string) {
	m, updatedAt := r.defaultModel()
	return LLMState{Source: m.Source, LLM: m.LLM, KeySet: m.Key != "", NoKey: m.NoKey, UpdatedAt: updatedAt}, m.Key
}

// defaultModel is the default entry, read as one, and when the dashboard last
// saved it. With nothing set it is the zero Model from the dashboard.
func (r *Registry) defaultModel() (Model, time.Time) {
	if m, ok := r.configModel(); ok {
		return m, time.Time{}
	}
	r.llmMu.RLock()
	defer r.llmMu.RUnlock()
	for _, e := range r.llm {
		if e.Default {
			return e.Model, e.updatedAt
		}
	}
	return Model{Source: SourceDashboard}, time.Time{}
}

// configModel is the entry of the config's llm: block, its key from the env
// var it names; ok is false when the config has none.
func (r *Registry) configModel() (Model, bool) {
	if !r.cfg.HasLLM() {
		return Model{}, false
	}
	key := envValue(r.cfg.LLM.APIKeyEnv)
	r.noteKey(key)
	return Model{ID: ConfigModelID, Name: entryName(r.cfg.LLM), LLM: r.cfg.LLM, Key: key, Default: true, Source: SourceConfig}, true
}

// ConfigFallbackID is the fixed ID of the entry llm.fallbacks[n-1] supplies:
// config-1 to config-4.
func ConfigFallbackID(n int) string { return fmt.Sprintf("%s-%d", ConfigModelID, n) }

// fallbackModels are the entries of llm.fallbacks, read-only like the
// config's, their keys from the env vars they name. They are never the
// default, and no team may use them.
func (r *Registry) fallbackModels() []Model {
	if !r.cfg.HasLLM() {
		return nil
	}
	out := make([]Model, 0, len(r.cfg.LLMFallbacks))
	for i, llm := range r.cfg.LLMFallbacks {
		key := envValue(llm.APIKeyEnv)
		r.noteKey(key)
		out = append(out, Model{ID: ConfigFallbackID(i + 1), Name: entryName(llm), LLM: llm, Key: key, Source: SourceConfig})
	}
	return out
}

// entryName is the name of a config entry, which has none of its own.
func entryName(llm config.LLM) string { return llm.Provider + "/" + llm.Model }

// GlobalModels returns the global entries a chain may name: those of Models,
// with llm.fallbacks right after the config's entry.
func (r *Registry) GlobalModels() []Model {
	out := r.Models()
	if fb := r.fallbackModels(); len(fb) > 0 {
		out = slices.Insert(out, 1, fb...) // the config's entry is first whenever fallbacks exist
	}
	return out
}

// TeamModels returns the entries of the team, oldest first. Entries without
// a usable key are in the list, with an empty Key.
func (r *Registry) TeamModels(teamID int64) []Model {
	r.llmMu.RLock()
	defer r.llmMu.RUnlock()
	var out []Model
	for _, m := range r.team {
		if m.TeamID == teamID {
			out = append(out, m)
		}
	}
	return out
}

// AllModels returns every entry: the global ones (GlobalModels), then every
// team's, by team.
func (r *Registry) AllModels() []Model {
	out := r.GlobalModels()
	r.llmMu.RLock()
	defer r.llmMu.RUnlock()
	return append(out, r.team...)
}

// HasAnyModel reports whether there is any entry at all, global or a team's,
// with a key or not: with none, no review can run.
func (r *Registry) HasAnyModel() bool {
	if len(r.GlobalModels()) > 0 {
		return true
	}
	r.llmMu.RLock()
	defer r.llmMu.RUnlock()
	return len(r.team) > 0
}

// LoadTeamModels reads every team's entries from the store again: LoadLLM
// does it, and the dashboard after it changed a team's entries. A key that
// can't be opened counts as not set; the log names the entry, never the key.
func (r *Registry) LoadTeamModels(ctx context.Context) error {
	if r.st == nil {
		return nil
	}
	r.teamLoadMu.Lock()
	defer r.teamLoadMu.Unlock()
	rows, err := r.st.AllTeamModels(ctx)
	if err != nil {
		return fmt.Errorf("read the team models: %w", err)
	}
	next := make([]Model, 0, len(rows))
	unopened := map[string]string{}
	for _, row := range rows {
		m := Model{ID: row.ID, Name: row.Name, LLM: config.LLM{Provider: row.Provider, Model: row.Model, BaseURL: row.BaseURL,
			ContextWindow: config.TokenCount(row.ContextWindow), MaxOutput: config.TokenCount(row.MaxOutput),
			Compaction: row.Compaction},
			Source: SourceTeam, TeamID: row.TeamID}
		m.Key, m.NoKey = r.openKey(row.APIKeySealed, row.NoKey, row.BaseURL, "a team model's", row.ID, r.teamUnopened, unopened)
		next = append(next, m)
	}
	r.teamUnopened = unopened
	r.llmMu.Lock()
	r.team = next
	r.llmMu.Unlock()
	return nil
}

// LoadLLM reads the list of models, and every team's entries
// (LoadTeamModels), from the store again: at startup, after the dashboard
// changed it, and at each reload of the pod, for the changes made in other
// pods. A key that can't be opened, because
// PERGENT_SH_SECRET_KEY changed, counts as not set. It holds a lock during the
// read, so ctx needs a time limit once the pod serves.
func (r *Registry) LoadLLM(ctx context.Context) error {
	if err := r.loadGlobal(ctx); err != nil {
		return err
	}
	return r.LoadTeamModels(ctx)
}

func (r *Registry) loadGlobal(ctx context.Context) error {
	if r.st == nil {
		return nil
	}
	r.loadMu.Lock()
	defer r.loadMu.Unlock()
	rows, err := r.st.LLMModels(ctx)
	if err != nil {
		return fmt.Errorf("read the models: %w", err)
	}
	next := make([]llmEntry, 0, len(rows))
	unopened := map[string]string{}
	for _, row := range rows {
		e := llmEntry{updatedAt: row.UpdatedAt, Model: Model{
			ID: row.ID, Name: row.Name, LLM: config.LLM{Provider: row.Provider, Model: row.Model, BaseURL: row.BaseURL,
				ContextWindow: config.TokenCount(row.ContextWindow), MaxOutput: config.TokenCount(row.MaxOutput),
				Compaction: row.Compaction},
			Default: row.Default, Source: SourceDashboard, TeamsMayUse: row.TeamsMayUse,
		}}
		e.Key, e.NoKey = r.openKey(row.APIKeySealed, row.NoKey, row.BaseURL, "a model's", row.ID, r.unopened, unopened)
		next = append(next, e)
	}
	r.unopened = unopened
	r.llmMu.Lock()
	r.llm = next
	r.llmMu.Unlock()
	return nil
}

// openKey opens the sealed key of a stored entry and notes it for
// redaction. key is "" when there is none or it can't be opened. One that
// can't be opened goes into unopened, and is logged with what names the entry
// and the entry's ID, never the key, unless the last load (before) had the
// same sealed value for the entry. noKey is the entry's no-key mark, kept only
// for an entry with nothing sealed and a base URL: a key that is stored but
// can't be opened leaves the entry unusable as before, and a hosted provider
// with no base URL always needs a key. An empty key is never noted (noteKey).
func (r *Registry) openKey(sealed []byte, markedNoKey bool, baseURL, what, id string, before, unopened map[string]string) (key string, noKey bool) {
	if len(sealed) > 0 && r.box != nil {
		if plain, err := r.box.Open(sealed); err == nil {
			key = string(plain)
		} else {
			unopened[id] = string(sealed)
			if before[id] != string(sealed) {
				r.logger().Warn(what+" api_key couldn't be opened with PERGENT_SH_SECRET_KEY; it counts as not set",
					"field", "api_key", "model_id", id)
			}
		}
	}
	r.noteKey(key)
	return key, EntryNoKey(sealed, markedNoKey, baseURL)
}

// EntryNoKey reports whether a stored entry runs with no key: it has the
// no-key mark, nothing sealed and a base URL. The dashboard shows the same.
func EntryNoKey(sealed []byte, marked bool, baseURL string) bool {
	return marked && len(sealed) == 0 && strings.TrimSpace(baseURL) != ""
}

// LLMKeys returns every LLM key held since start, the one in use and those
// it replaced, for redacting them from anything bound for a log or a page.
func (r *Registry) LLMKeys() []string {
	if r.cfg.HasLLM() {
		r.noteKey(envValue(r.cfg.LLM.APIKeyEnv))
		for _, fb := range r.cfg.LLMFallbacks {
			r.noteKey(envValue(fb.APIKeyEnv))
		}
	}
	r.llmMu.RLock()
	defer r.llmMu.RUnlock()
	return slices.Sorted(slices.Values(r.llmSeen))
}

// Redact is text with every LLM key LLMKeys holds replaced by "***": the one
// way anything bound for a log, the store or a page is cleaned of them. The
// longest key goes first: a key that is the start of another would otherwise
// leave the rest of the longer one in the text.
func (r *Registry) Redact(text string) string {
	keys := r.LLMKeys()
	slices.SortStableFunc(keys, func(a, b string) int { return len(b) - len(a) })
	for _, key := range keys {
		text = strings.ReplaceAll(text, key, "***")
	}
	return text
}

// noteKey adds key to the keys Redact hides. An empty key is never added:
// an entry that needs no key has none, and replacing "" would put "***"
// between every 2 characters of a text.
func (r *Registry) noteKey(key string) {
	if key == "" {
		return
	}
	r.llmMu.Lock()
	defer r.llmMu.Unlock()
	if !slices.Contains(r.llmSeen, key) {
		r.llmSeen = append(r.llmSeen, key)
	}
}
