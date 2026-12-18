// Package github is a small GitHub REST client: repositories, pull requests,
// compare, contents, issue comments, check runs and reviews, authenticated
// either as a GitHub App installation (see App) or with a plain token (see
// NewTokenClient).
//
// Errors never contain a token: it travels only in the Authorization header,
// which is never sent to another host on a redirect or a pagination link, and
// any copy of it in a response body is masked before it reaches an error.
package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gopaytech/pergent.sh/internal/forge"
	"github.com/gopaytech/pergent.sh/internal/lease"
)

const (
	// DefaultAPIURL is GitHub.com's REST API.
	DefaultAPIURL = "https://api.github.com"

	apiVersion  = "2022-11-28"
	userAgent   = "pergent-sh"
	acceptJSON  = "application/vnd.github+json"
	acceptRaw   = "application/vnd.github.raw+json"
	expiryField = "GitHub-Authentication-Token-Expiration"

	maxRetries    = 3
	maxRetryAfter = 30 * time.Second
	maxResponse   = 32 << 20
	storedBody    = 4096
	perPage       = "100"
	maxPages      = 100
)

// Client calls the GitHub REST API with one credential: a fixed token
// (NewTokenClient) or an App installation's token (App.Client).
type Client struct {
	base  string
	hc    *http.Client
	token func(ctx context.Context) (string, error) // nil: no Authorization
	sleep func(ctx context.Context, d time.Duration) error
	now   func() time.Time

	mu        sync.Mutex
	expiry    time.Time
	hasExpiry bool
}

// NewTokenClient returns a client that authenticates with token, for example
// a bot user's fine-grained personal access token. An empty apiURL is
// GitHub.com. A nil hc gets a client with a 30 s timeout; the client uses a
// copy of hc that refuses redirects to another host.
func NewTokenClient(apiURL, token string, hc *http.Client) *Client {
	return newClient(apiURL, safeHTTPClient(hc), func(context.Context) (string, error) { return token, nil })
}

func newClient(apiURL string, hc *http.Client, token func(context.Context) (string, error)) *Client {
	return &Client{
		base:  normalizeBase(apiURL),
		hc:    hc,
		token: token,
		sleep: sleepCtx,
		now:   time.Now,
	}
}

func normalizeBase(apiURL string) string {
	if apiURL == "" {
		return DefaultAPIURL
	}
	return strings.TrimRight(apiURL, "/")
}

// TokenExpiry is the expiry GitHub last reported for this client's token in
// the GitHub-Authentication-Token-Expiration response header. ok is false
// until a response carried it (tokens without an expiry never do).
func (c *Client) TokenExpiry() (t time.Time, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.expiry, c.hasExpiry
}

// safeHTTPClient returns a copy of hc (nil: a 30 s timeout client) that
// follows a redirect only to the same scheme and host: Go forwards the
// Authorization header on a same-host redirect, and we refuse the rest.
func safeHTTPClient(hc *http.Client) *http.Client {
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	own := *hc
	own.CheckRedirect = sameHostRedirects(hc.CheckRedirect)
	return &own
}

// errCrossHostRedirect is a redirect the client refused to follow.
var errCrossHostRedirect = errors.New("github: refused a redirect to another host or scheme")

func sameHostRedirects(next func(*http.Request, []*http.Request) error) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		first := via[0].URL
		if req.URL.Host != first.Host || req.URL.Scheme != first.Scheme {
			return errCrossHostRedirect
		}
		if next != nil {
			return next(req, via)
		}
		if len(via) >= 10 {
			return errors.New("github: stopped after 10 redirects")
		}
		return nil
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	var ended <-chan struct{} // nil with no term, so it never comes
	if term := lease.From(ctx); term != nil {
		ended = term.Done()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-ended:
		return lease.ErrNotLeader
	case <-t.C:
		return nil
	}
}

var errBadSegment = errors.New("github: invalid path segment")

// segment escapes one URL path segment ("/" becomes %2F). A segment that
// would change the path ("", ".", "..") is refused.
func segment(s string) (string, error) {
	if s == "" || s == "." || s == ".." {
		return "", errBadSegment
	}
	return url.PathEscape(s), nil
}

// repoPath is /repos/{owner}/{repo} followed by rest, which is already escaped.
func repoPath(owner, repo string, rest ...string) (string, error) {
	o, err := segment(owner)
	if err != nil {
		return "", err
	}
	r, err := segment(repo)
	if err != nil {
		return "", err
	}
	return "/repos/" + o + "/" + r + strings.Join(rest, ""), nil
}

// filePath escapes a repository path segment by segment; the slashes between
// segments stay literal, as GitHub's contents API expects. "" is the root.
func filePath(p string) (string, error) {
	p = strings.Trim(p, "/")
	if p == "" {
		return "", nil
	}
	parts := strings.Split(p, "/")
	for i, s := range parts {
		e, err := segment(s)
		if err != nil {
			return "", err
		}
		parts[i] = e
	}
	return "/" + strings.Join(parts, "/"), nil
}

func id(n int64) string { return "/" + strconv.FormatInt(n, 10) }

// response is a successful (2xx) reply.
type response struct {
	status int
	header http.Header
	body   []byte
}

// do sends one request to path (already escaped, relative to the API URL),
// retrying as send does.
func (c *Client) do(ctx context.Context, method, path string, query url.Values, body any, accept string) (*response, error) {
	return c.doMax(ctx, method, path, query, body, accept, maxResponse)
}

// doMax is do with a reply limit: a reply of more than limit bytes is
// ErrTooLarge, and no more than limit+1 bytes of it are read.
func (c *Client) doMax(ctx context.Context, method, path string, query url.Values, body any, accept string, limit int) (*response, error) {
	return c.doTry(ctx, method, path, query, body, accept, limit, true)
}

// doOnce is do for a request that must not be sent twice (a POST that
// creates something): a 429, a 5xx or a connection error is returned, not
// retried, since the first attempt may have been applied.
func (c *Client) doOnce(ctx context.Context, method, path string, query url.Values, body any, accept string) (*response, error) {
	return c.doTry(ctx, method, path, query, body, accept, maxResponse, false)
}

func (c *Client) doTry(ctx context.Context, method, path string, query url.Values, body any, accept string, limit int, again bool) (*response, error) {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return nil, fmt.Errorf("github: encoding request: %w", err)
		}
	}
	u, err := url.Parse(c.base + path)
	if err != nil {
		return nil, errors.New("github: invalid API URL or path")
	}
	if len(query) > 0 {
		u.RawQuery = query.Encode()
	}
	return c.try(ctx, method, u.String(), payload, accept, limit, again, nil)
}

// doHeaders is doMax with extra request headers. With If-None-Match set, a
// 304 is a normal reply (status 304, no body), not an error, and not retried.
func (c *Client) doHeaders(ctx context.Context, method, path string, query url.Values, accept string, extra http.Header) (*response, error) {
	u, err := url.Parse(c.base + path)
	if err != nil {
		return nil, errors.New("github: invalid API URL or path")
	}
	if len(query) > 0 {
		u.RawQuery = query.Encode()
	}
	return c.try(ctx, method, u.String(), nil, accept, maxResponse, true, extra)
}

// retry says whether a failed attempt may be retried and how long to wait
// (0: the exponential backoff).
type retry struct {
	ok   bool
	wait time.Duration
}

// send sends a request, retrying 429, 5xx, a rate-limited 403 and connection
// errors up to 3 times. A non-2xx final reply is *APIError.
func (c *Client) send(ctx context.Context, method, rawURL string, payload []byte, accept string, limit int) (*response, error) {
	return c.try(ctx, method, rawURL, payload, accept, limit, true, nil)
}

// try is send with retrying optional: without it the first reply or error is
// final.
func (c *Client) try(ctx context.Context, method, rawURL string, payload []byte, accept string, limit int, again bool, extra http.Header) (*response, error) {
	delay := time.Second
	for attempt := 0; ; attempt++ {
		resp, r, err := c.once(ctx, method, rawURL, payload, accept, limit, extra)
		if err == nil {
			return resp, nil
		}
		if !again || attempt >= maxRetries || !r.ok {
			return nil, err
		}
		// Not waited for: the retry would be refused.
		if lerr := lease.Check(ctx); lerr != nil {
			return nil, lerr
		}
		if ctx.Err() != nil {
			return nil, err
		}
		wait := delay
		if r.wait > 0 {
			wait = min(r.wait, maxRetryAfter)
		}
		delay *= 2
		if serr := c.sleep(ctx, wait); serr != nil {
			if lerr := lease.Check(ctx); lerr != nil {
				return nil, lerr
			}
			return nil, err
		}
	}
}

// connError is a transport failure. It carries no URL query or headers.
type connError struct{ msg string }

func (e *connError) Error() string { return e.msg }

// ConnectionFailed reports whether err is a transport failure: no answer came
// from GitHub, for example a refused connection or a request that ran out of
// time. An answer with an error status is *APIError instead.
func ConnectionFailed(err error) bool {
	var ce *connError
	return errors.As(err, &ce)
}

func (c *Client) once(ctx context.Context, method, rawURL string, payload []byte, accept string, limit int, extra http.Header) (*response, retry, error) {
	var tok string
	if c.token != nil {
		var err error
		if tok, err = c.token(ctx); err != nil {
			return nil, retry{}, err
		}
	}
	var rd io.Reader
	if payload != nil {
		rd = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, rd)
	if err != nil {
		return nil, retry{}, errors.New("github: building request")
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("X-GitHub-Api-Version", apiVersion)
	req.Header.Set("User-Agent", userAgent)
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range extra {
		req.Header[http.CanonicalHeaderKey(k)] = v
	}
	res, err := lease.Do(c.hc, req)
	if errors.Is(err, errCrossHostRedirect) {
		// Not a connection failure: retrying would only be refused again.
		return nil, retry{}, errCrossHostRedirect
	}
	if errors.Is(err, lease.ErrNotLeader) {
		// The same. Bare, because err also quotes the URL.
		return nil, retry{}, lease.ErrNotLeader
	}
	if err != nil {
		var ue *url.Error
		reason := err.Error()
		if errors.As(err, &ue) {
			reason = ue.Err.Error()
		}
		return nil, retry{ok: true}, &connError{msg: fmt.Sprintf("github: %s request failed: %s", method, mask(tok, reason))}
	}
	defer res.Body.Close()
	c.noteExpiry(res.Header)
	data, err := io.ReadAll(io.LimitReader(res.Body, int64(limit)+1))
	if errors.Is(err, lease.ErrNotLeader) {
		return nil, retry{}, lease.ErrNotLeader
	}
	if err != nil {
		return nil, retry{ok: true}, &connError{msg: fmt.Sprintf("github: reading response: %s", mask(tok, err.Error()))}
	}
	if len(data) > limit {
		return nil, retry{}, ErrTooLarge
	}
	if res.StatusCode >= 200 && res.StatusCode < 300 ||
		res.StatusCode == http.StatusNotModified && extra.Get("If-None-Match") != "" {
		return &response{status: res.StatusCode, header: res.Header, body: data}, retry{}, nil
	}
	// Mask before cutting: a cut through the token would leave part of it.
	stored := mask(tok, string(data))
	if len(stored) > storedBody {
		stored = truncateUTF8(stored, storedBody)
	}
	r := c.retryFor(res)
	return nil, r, &APIError{Status: res.StatusCode, Body: stored,
		RateLimited: res.StatusCode == http.StatusForbidden && r.ok}
}

// retryFor decides whether a non-2xx reply is retried: 429 and 5xx always, a
// 403 only when it is a rate limit (X-RateLimit-Remaining: 0, or a secondary
// limit's Retry-After). The wait is Retry-After, else the time until
// X-RateLimit-Reset.
func (c *Client) retryFor(res *http.Response) retry {
	limited := strings.TrimSpace(res.Header.Get("X-RateLimit-Remaining")) == "0"
	var wait time.Duration
	if s, err := strconv.Atoi(strings.TrimSpace(res.Header.Get("Retry-After"))); err == nil && s > 0 {
		wait = time.Duration(s) * time.Second
	} else if limited {
		if reset, err := strconv.ParseInt(strings.TrimSpace(res.Header.Get("X-RateLimit-Reset")), 10, 64); err == nil {
			if d := time.Unix(reset, 0).Sub(c.now()); d > 0 {
				wait = d
			}
		}
	}
	switch {
	case res.StatusCode == http.StatusTooManyRequests, res.StatusCode >= 500:
		return retry{ok: true, wait: wait}
	case res.StatusCode == http.StatusForbidden && (limited || wait > 0):
		return retry{ok: true, wait: wait}
	}
	return retry{}
}

var expiryLayouts = []string{"2006-01-02 15:04:05 MST", "2006-01-02 15:04:05 -0700", time.RFC3339}

// noteExpiry records the token expiry GitHub reports for a fine-grained
// personal access token.
func (c *Client) noteExpiry(h http.Header) {
	v := strings.TrimSpace(h.Get(expiryField))
	if v == "" {
		return
	}
	for _, layout := range expiryLayouts {
		if t, err := time.Parse(layout, v); err == nil {
			c.mu.Lock()
			c.expiry, c.hasExpiry = t.UTC(), true
			c.mu.Unlock()
			return
		}
	}
}

// mask removes tok from text that may reach an error.
func mask(tok, s string) string {
	if tok == "" {
		return s
	}
	return strings.ReplaceAll(s, tok, "***")
}

func decode(data []byte, out any) error {
	if err := json.Unmarshal(data, out); err != nil {
		return errors.New("github: decoding response: invalid JSON")
	}
	return nil
}

func (c *Client) getJSON(ctx context.Context, path string, query url.Values, out any) error {
	resp, err := c.do(ctx, http.MethodGet, path, query, nil, acceptJSON)
	if err != nil {
		return err
	}
	return decode(resp.body, out)
}

// paginate calls fn with each page's body, following the Link header's
// rel="next" URL, which must be on the API's own scheme and host.
func (c *Client) paginate(ctx context.Context, path string, fn func(body []byte) error) error {
	return c.paginateTimed(ctx, path, 0, fn)
}

// paginateTimed is paginate with each page's request (retries included)
// bounded by pageTimeout; 0 means only ctx bounds it.
func (c *Client) paginateTimed(ctx context.Context, path string, pageTimeout time.Duration, fn func(body []byte) error) error {
	base, err := url.Parse(c.base)
	if err != nil {
		return errors.New("github: invalid API URL")
	}
	u, err := url.Parse(c.base + path)
	if err != nil {
		return errors.New("github: invalid API URL or path")
	}
	// A query already in path (check_name, filter) stays.
	q := u.Query()
	q.Set("per_page", perPage)
	u.RawQuery = q.Encode()
	next := u.String()
	for page := 0; ; page++ {
		if page >= maxPages {
			return fmt.Errorf("github: more than %d pages", maxPages)
		}
		pctx, cancel := ctx, context.CancelFunc(func() {})
		if pageTimeout > 0 {
			pctx, cancel = context.WithTimeout(ctx, pageTimeout)
		}
		resp, err := c.send(pctx, http.MethodGet, next, nil, acceptJSON, maxResponse)
		cancel()
		if err != nil {
			return err
		}
		if err := fn(resp.body); err != nil {
			return err
		}
		link := nextLink(resp.header.Get("Link"))
		if link == "" {
			return nil
		}
		nu, err := url.Parse(link)
		if err != nil || nu.Scheme != base.Scheme || nu.Host != base.Host {
			return errors.New("github: refused a pagination link to another host or scheme")
		}
		next = nu.String()
	}
}

// nextLink returns the rel="next" URL of a Link header, or "".
func nextLink(h string) string {
	for _, part := range strings.Split(h, ",") {
		part = strings.TrimSpace(part)
		end := strings.Index(part, ">")
		if !strings.HasPrefix(part, "<") || end < 0 {
			continue
		}
		for _, p := range strings.Split(part[end+1:], ";") {
			p = strings.TrimSpace(p)
			if !strings.HasPrefix(p, "rel=") {
				continue
			}
			for _, rel := range strings.Fields(strings.Trim(p[len("rel="):], `"`)) {
				if rel == "next" {
					return part[1:end]
				}
			}
		}
	}
	return ""
}

func refQuery(ref string) url.Values {
	if ref == "" {
		return nil
	}
	return url.Values{"ref": {ref}}
}

func (c *Client) postID(ctx context.Context, method, path string, body any) (int64, error) {
	resp, err := c.do(ctx, method, path, nil, body, acceptJSON)
	if err != nil {
		return 0, err
	}
	var out struct {
		ID int64 `json:"id"`
	}
	if err := decode(resp.body, &out); err != nil {
		return 0, err
	}
	return out.ID, nil
}

// CurrentUser returns the user the token belongs to (GET /user). An App
// installation token has no user; this is for NewTokenClient.
func (c *Client) CurrentUser(ctx context.Context) (User, error) {
	var u User
	err := c.getJSON(ctx, "/user", nil, &u)
	return u, err
}

// Repo returns a repository. One the credential can't see is ErrNotFound.
func (c *Client) Repo(ctx context.Context, owner, repo string) (Repository, error) {
	var r Repository
	p, err := repoPath(owner, repo)
	if err != nil {
		return r, err
	}
	err = c.getJSON(ctx, p, nil, &r)
	return r, err
}

// UserByLogin returns the user called login (GET /users/{login}). An unknown
// login is ErrNotFound.
func (c *Client) UserByLogin(ctx context.Context, login string) (User, error) {
	var u User
	if login == "" || strings.Contains(login, "/") {
		return u, fmt.Errorf("user %q: %w", login, ErrNotFound)
	}
	err := c.getJSON(ctx, "/users/"+url.PathEscape(login), nil, &u)
	return u, err
}

// RepoAccess is what a user token may do in a repository.
type RepoAccess struct {
	// ID is the repository's ID.
	ID int64
	// FullName is the repository's owner/name as GitHub spells it.
	FullName string
	// Private is true for a private or internal repository.
	Private bool
	// Pull is the user's read access (permissions.pull).
	Pull bool
}

// RepoAccess returns the token user's access to a repository, from GET
// /repos/{owner}/{repo}. One the user can't see is ErrNotFound. A token
// without a user (an App installation's) gets no permissions, so Pull is
// false.
func (c *Client) RepoAccess(ctx context.Context, owner, repo string) (RepoAccess, error) {
	p, err := repoPath(owner, repo)
	if err != nil {
		return RepoAccess{}, err
	}
	var r struct {
		ID          int64  `json:"id"`
		FullName    string `json:"full_name"`
		Private     bool   `json:"private"`
		Permissions struct {
			Pull bool `json:"pull"`
		} `json:"permissions"`
	}
	if err := c.getJSON(ctx, p, nil, &r); err != nil {
		return RepoAccess{}, err
	}
	return RepoAccess{ID: r.ID, FullName: r.FullName, Private: r.Private, Pull: r.Permissions.Pull}, nil
}

// branchRule is one rule the repository's active rulesets apply to a branch.
type branchRule struct {
	Type       string `json:"type"`
	Parameters struct {
		RequiredApprovingReviewCount   int  `json:"required_approving_review_count"`
		RequiredReviewThreadResolution bool `json:"required_review_thread_resolution"`
	} `json:"parameters"`
}

// branchRules calls fn with each page of the rules the repository's active
// rulesets apply to branch (GET /repos/{owner}/{repo}/rules/branches/{branch},
// readable with the metadata permission).
func (c *Client) branchRules(ctx context.Context, owner, repo, branch string, fn func([]branchRule)) error {
	b, err := filePath(branch)
	if err != nil || b == "" {
		return errBadSegment
	}
	p, err := repoPath(owner, repo, "/rules/branches", b)
	if err != nil {
		return err
	}
	return c.paginate(ctx, p, func(body []byte) error {
		var rules []branchRule
		if err := decode(body, &rules); err != nil {
			return err
		}
		fn(rules)
		return nil
	})
}

// RulesetApprovals is the highest required_approving_review_count of the
// pull_request rules the repository's active rulesets apply to branch
// (readable with the metadata permission); found is false when none does.
func (c *Client) RulesetApprovals(ctx context.Context, owner, repo, branch string) (n int, found bool, err error) {
	err = c.branchRules(ctx, owner, repo, branch, func(rules []branchRule) {
		for _, r := range rules {
			if r.Type == "pull_request" {
				n, found = max(n, r.Parameters.RequiredApprovingReviewCount), true
			}
		}
	})
	if err != nil {
		return 0, false, err
	}
	return n, found, nil
}

// BranchRuleTypes lists the type of every rule the repository's active
// rulesets apply to branch, in GitHub's order ("pull_request", "update",
// "required_status_checks", ...).
func (c *Client) BranchRuleTypes(ctx context.Context, owner, repo, branch string) ([]string, error) {
	var types []string
	err := c.branchRules(ctx, owner, repo, branch, func(rules []branchRule) {
		for _, r := range rules {
			types = append(types, r.Type)
		}
	})
	if err != nil {
		return nil, err
	}
	return types, nil
}

// Branch reads branch (GET /repos/{owner}/{repo}/branches/{branch}). A branch
// that doesn't exist, as in a repository with no commits, is ErrNotFound.
func (c *Client) Branch(ctx context.Context, owner, repo, branch string) (Branch, error) {
	b, err := filePath(branch)
	if err != nil || b == "" {
		return Branch{}, errBadSegment
	}
	p, err := repoPath(owner, repo, "/branches", b)
	if err != nil {
		return Branch{}, err
	}
	var out struct {
		Commit struct {
			SHA string `json:"sha"`
		} `json:"commit"`
		Protected  bool `json:"protected"`
		Protection *struct {
			RequiredStatusChecks *struct {
				Contexts []string `json:"contexts"`
				Checks   []struct {
					Context string `json:"context"`
				} `json:"checks"`
			} `json:"required_status_checks"`
		} `json:"protection"`
	}
	if err := c.getJSON(ctx, p, nil, &out); err != nil {
		return Branch{}, err
	}
	br := Branch{Commit: out.Commit.SHA, Protected: out.Protected, ProtectionShown: out.Protection != nil}
	if out.Protection != nil && out.Protection.RequiredStatusChecks != nil {
		names := map[string]bool{}
		for _, name := range out.Protection.RequiredStatusChecks.Contexts {
			names[name] = name != ""
		}
		for _, ch := range out.Protection.RequiredStatusChecks.Checks {
			names[ch.Context] = ch.Context != ""
		}
		for _, ok := range names {
			if ok {
				br.RequiredChecks++
			}
		}
	}
	return br, nil
}

// BranchProtection reads branch's classic protection rule
// (GET /repos/{owner}/{repo}/branches/{branch}/protection). Reading it needs
// the Administration permission; GitHub answers 404 when the branch has no
// such rule, or the caller can't see it.
func (c *Client) BranchProtection(ctx context.Context, owner, repo, branch string) (Protection, error) {
	b, err := filePath(branch)
	if err != nil || b == "" {
		return Protection{}, errBadSegment
	}
	p, err := repoPath(owner, repo, "/branches", b, "/protection")
	if err != nil {
		return Protection{}, err
	}
	var out struct {
		RequiredStatusChecks *struct {
			Contexts []string `json:"contexts"`
			Checks   []struct {
				Context string `json:"context"`
			} `json:"checks"`
		} `json:"required_status_checks"`
		RequiredPullRequestReviews *struct{} `json:"required_pull_request_reviews"`
		Restrictions               *struct{} `json:"restrictions"`
		LockBranch                 *struct {
			Enabled bool `json:"enabled"`
		} `json:"lock_branch"`
	}
	if err := c.getJSON(ctx, p, nil, &out); err != nil {
		return Protection{}, err
	}
	pr := Protection{
		PullRequestReviews: out.RequiredPullRequestReviews != nil,
		Restrictions:       out.Restrictions != nil,
		Locked:             out.LockBranch != nil && out.LockBranch.Enabled,
	}
	if out.RequiredStatusChecks != nil {
		names := map[string]bool{}
		for _, name := range out.RequiredStatusChecks.Contexts {
			names[name] = name != ""
		}
		for _, ch := range out.RequiredStatusChecks.Checks {
			names[ch.Context] = ch.Context != ""
		}
		for _, ok := range names {
			if ok {
				pr.RequiredChecks++
			}
		}
	}
	return pr, nil
}

// ProtectionApprovals is the required_approving_review_count of branch's
// classic protection rule. Reading it needs the Administration permission;
// GitHub answers 404 when the branch has no such rule, or the caller can't
// see it.
func (c *Client) ProtectionApprovals(ctx context.Context, owner, repo, branch string) (int, error) {
	b, err := filePath(branch)
	if err != nil || b == "" {
		return 0, errBadSegment
	}
	p, err := repoPath(owner, repo, "/branches", b, "/protection/required_pull_request_reviews")
	if err != nil {
		return 0, err
	}
	var r struct {
		RequiredApprovingReviewCount int `json:"required_approving_review_count"`
	}
	err = c.getJSON(ctx, p, nil, &r)
	return r.RequiredApprovingReviewCount, err
}

// PullRequest returns one pull request.
func (c *Client) PullRequest(ctx context.Context, owner, repo string, number int64) (PullRequest, error) {
	var pr PullRequest
	p, err := repoPath(owner, repo, "/pulls", id(number))
	if err != nil {
		return pr, err
	}
	err = c.getJSON(ctx, p, nil, &pr)
	return pr, err
}

// OpenPullsUpdatedSince returns the open pull requests of a repository,
// newest change first, until the first one that changed before since (it and
// the ones after it are left out). It reads at most maxPages pages of 100;
// complete is false when it stopped there with more pages to read.
// If etag is not "", the first page is sent with If-None-Match: a 304 gives
// notModified true and no pull requests. newETag is the first page's ETag.
func (c *Client) OpenPullsUpdatedSince(ctx context.Context, owner, repo string, since time.Time, etag string, maxPages int) (prs []PullRequest, newETag string, notModified bool, complete bool, err error) {
	p, err := repoPath(owner, repo, "/pulls")
	if err != nil {
		return nil, "", false, false, err
	}
	base, err := url.Parse(c.base)
	if err != nil {
		return nil, "", false, false, errors.New("github: invalid API URL")
	}
	u, err := url.Parse(c.base + p)
	if err != nil {
		return nil, "", false, false, errors.New("github: invalid API URL or path")
	}
	q := url.Values{"state": {"open"}, "sort": {"updated"}, "direction": {"desc"}, "per_page": {perPage}}
	u.RawQuery = q.Encode()
	next := u.String()
	for page := 1; ; page++ {
		var resp *response
		if page == 1 && etag != "" {
			resp, err = c.doHeaders(ctx, http.MethodGet, p, q, acceptJSON, http.Header{"If-None-Match": {etag}})
		} else {
			resp, err = c.send(ctx, http.MethodGet, next, nil, acceptJSON, maxResponse)
		}
		if err != nil {
			return nil, "", false, false, err
		}
		if page == 1 {
			newETag = resp.header.Get("ETag")
			if resp.status == http.StatusNotModified {
				return nil, newETag, true, true, nil
			}
		}
		var got []PullRequest
		if err := decode(resp.body, &got); err != nil {
			return nil, "", false, false, err
		}
		for _, pr := range got {
			if pr.UpdatedAt.Before(since) {
				return prs, newETag, false, true, nil
			}
			prs = append(prs, pr)
		}
		link := nextLink(resp.header.Get("Link"))
		if link == "" {
			return prs, newETag, false, true, nil
		}
		if page >= maxPages {
			return prs, newETag, false, false, nil
		}
		nu, err := url.Parse(link)
		if err != nil || nu.Scheme != base.Scheme || nu.Host != base.Host {
			return nil, "", false, false, errors.New("github: refused a pagination link to another host or scheme")
		}
		next = nu.String()
	}
}

// Compare returns the merge base of base and head
// (GET compare/{base}...{head}, merge_base_commit.sha).
func (c *Client) Compare(ctx context.Context, owner, repo, base, head string) (string, error) {
	b, err := segment(base)
	if err != nil {
		return "", err
	}
	h, err := segment(head)
	if err != nil {
		return "", err
	}
	p, err := repoPath(owner, repo, "/compare/", b, "...", h)
	if err != nil {
		return "", err
	}
	var out struct {
		MergeBaseCommit struct {
			SHA string `json:"sha"`
		} `json:"merge_base_commit"`
	}
	if err := c.getJSON(ctx, p, nil, &out); err != nil {
		return "", err
	}
	return out.MergeBaseCommit.SHA, nil
}

// CommitSHA returns the commit a branch, tag or commit ref points at (GET
// /repos/{owner}/{repo}/commits/{ref}). A ref GitHub can't resolve is
// ErrNotFound (404) or a 422 *APIError.
func (c *Client) CommitSHA(ctx context.Context, owner, repo, ref string) (string, error) {
	r, err := segment(ref)
	if err != nil {
		return "", err
	}
	p, err := repoPath(owner, repo, "/commits/", r)
	if err != nil {
		return "", err
	}
	var out struct {
		SHA string `json:"sha"`
	}
	if err := c.getJSON(ctx, p, nil, &out); err != nil {
		return "", err
	}
	if out.SHA == "" {
		return "", errors.New("github: commit has no sha")
	}
	return out.SHA, nil
}

// File returns a file's raw content at ref. A missing file is nil, false, nil,
// and so is a directory: GitHub answers a directory with its JSON listing
// whatever media type was asked for, which is not a file (as on GitLab).
func (c *Client) File(ctx context.Context, owner, repo, path, ref string) ([]byte, bool, error) {
	return c.FileMax(ctx, owner, repo, path, ref, maxResponse)
}

// FileMax is File for a file that may not be trusted to be small: one of more
// than max bytes is nil, false, ErrTooLarge, and no more than max+1 bytes of
// it are read.
func (c *Client) FileMax(ctx context.Context, owner, repo, path, ref string, max int) ([]byte, bool, error) {
	fp, err := filePath(path)
	if err != nil {
		return nil, false, err
	}
	p, err := repoPath(owner, repo, "/contents", fp)
	if err != nil {
		return nil, false, err
	}
	resp, err := c.doMax(ctx, http.MethodGet, p, refQuery(ref), nil, acceptRaw, max)
	if errors.Is(err, ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if isListing(resp) {
		return nil, false, nil
	}
	return resp.body, true, nil
}

// isListing reports whether a contents response is a directory listing: JSON
// (a raw file never is) whose body is an array.
func isListing(resp *response) bool {
	mt, _, _ := mime.ParseMediaType(resp.header.Get("Content-Type"))
	return mt == "application/json" && bytes.HasPrefix(bytes.TrimSpace(resp.body), []byte("["))
}

// Tree lists one directory at ref (non-recursive) through the contents API.
// A missing directory, or a path that isn't one, is nil, nil.
func (c *Client) Tree(ctx context.Context, owner, repo, path, ref string) ([]TreeEntry, error) {
	fp, err := filePath(path)
	if err != nil {
		return nil, err
	}
	p, err := repoPath(owner, repo, "/contents", fp)
	if err != nil {
		return nil, err
	}
	resp, err := c.do(ctx, http.MethodGet, p, refQuery(ref), nil, acceptJSON)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !bytes.HasPrefix(bytes.TrimSpace(resp.body), []byte("[")) {
		return nil, nil // a file, symlink or submodule: an object, not a listing
	}
	var raw []struct {
		Name string `json:"name"`
		Path string `json:"path"`
		Type string `json:"type"`
	}
	if err := decode(resp.body, &raw); err != nil {
		return nil, err
	}
	out := make([]TreeEntry, 0, len(raw))
	for _, e := range raw {
		t := e.Type
		switch t {
		case "file":
			t = "blob"
		case "dir":
			t = "tree"
		case "submodule":
			t = "commit"
		}
		out = append(out, TreeEntry{Name: e.Name, Path: e.Path, Type: t})
	}
	return out, nil
}

// IssueComments returns every conversation comment on a pull request.
func (c *Client) IssueComments(ctx context.Context, owner, repo string, number int64) ([]Comment, error) {
	p, err := repoPath(owner, repo, "/issues", id(number), "/comments")
	if err != nil {
		return nil, err
	}
	var out []Comment
	err = c.paginate(ctx, p, func(body []byte) error {
		var page []Comment
		if err := decode(body, &page); err != nil {
			return err
		}
		out = append(out, page...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// IssueComment returns one conversation comment. A missing comment is
// ErrNotFound.
func (c *Client) IssueComment(ctx context.Context, owner, repo string, commentID int64) (Comment, error) {
	var cm Comment
	p, err := repoPath(owner, repo, "/issues/comments", id(commentID))
	if err != nil {
		return cm, err
	}
	err = c.getJSON(ctx, p, nil, &cm)
	return cm, err
}

// CreateIssueComment adds a conversation comment to a pull request and
// returns its ID.
func (c *Client) CreateIssueComment(ctx context.Context, owner, repo string, number int64, body string) (int64, error) {
	p, err := repoPath(owner, repo, "/issues", id(number), "/comments")
	if err != nil {
		return 0, err
	}
	return c.postID(ctx, http.MethodPost, p, map[string]string{"body": body})
}

// UpdateIssueComment replaces a comment's body. A missing comment is
// ErrNotFound.
func (c *Client) UpdateIssueComment(ctx context.Context, owner, repo string, commentID int64, body string) error {
	p, err := repoPath(owner, repo, "/issues/comments", id(commentID))
	if err != nil {
		return err
	}
	_, err = c.do(ctx, http.MethodPatch, p, nil, map[string]string{"body": body}, acceptJSON)
	return err
}

// ReactToIssueComment adds a reaction (content: eyes, +1, -1, ...) to a
// conversation comment as this client's identity. Reacting again with the
// same content is not an error. A missing comment is ErrNotFound.
func (c *Client) ReactToIssueComment(ctx context.Context, owner, repo string, commentID int64, content string) error {
	p, err := repoPath(owner, repo, "/issues/comments", id(commentID), "/reactions")
	if err != nil {
		return err
	}
	_, err = c.do(ctx, http.MethodPost, p, nil, map[string]string{"content": content}, acceptJSON)
	return err
}

// Collaborator is a user's permission on a repository.
type Collaborator struct {
	// Permission is GitHub's legacy level: admin, write, read or none
	// (maintain maps to write and triage to read).
	Permission string `json:"permission"`
	// Role is the repository role: admin, maintain, write, triage, read, or
	// the name of a custom role. It is empty when GitHub doesn't say.
	Role string `json:"role_name"`
	// Flags is what the user can do (user.permissions); nil when GitHub
	// doesn't say. It is what tells a custom role's reach.
	Flags *CollaboratorFlags `json:"-"`
}

// CollaboratorFlags are the permission flags GitHub reports for a user.
type CollaboratorFlags struct {
	Admin, Maintain, Push bool
}

// CollaboratorPermission returns a user's permission on a repository, from
// GET /repos/{owner}/{repo}/collaborators/{login}/permission. A user GitHub
// doesn't know is ErrNotFound.
func (c *Client) CollaboratorPermission(ctx context.Context, owner, repo, login string) (Collaborator, error) {
	l, err := segment(login)
	if err != nil {
		return Collaborator{}, err
	}
	p, err := repoPath(owner, repo, "/collaborators/", l, "/permission")
	if err != nil {
		return Collaborator{}, err
	}
	var out struct {
		Collaborator
		User struct {
			Permissions *struct {
				Admin    bool `json:"admin"`
				Maintain bool `json:"maintain"`
				Push     bool `json:"push"`
			} `json:"permissions"`
		} `json:"user"`
	}
	if err := c.getJSON(ctx, p, nil, &out); err != nil {
		return Collaborator{}, err
	}
	if f := out.User.Permissions; f != nil {
		out.Flags = &CollaboratorFlags{Admin: f.Admin, Maintain: f.Maintain, Push: f.Push}
	}
	return out.Collaborator, nil
}

type checkRunOutput struct {
	Title   string `json:"title"`
	Summary string `json:"summary"`
}

type checkRun struct {
	Name       string         `json:"name"`
	HeadSHA    string         `json:"head_sha"`
	Status     string         `json:"status"`
	Conclusion string         `json:"conclusion,omitempty"`
	Output     checkRunOutput `json:"output"`
}

// CreateCheckRun creates a check run on headSHA and returns its ID. The
// conclusion is sent only when status is "completed".
func (c *Client) CreateCheckRun(ctx context.Context, owner, repo, name, headSHA, status, conclusion, title, summary string) (int64, error) {
	p, err := repoPath(owner, repo, "/check-runs")
	if err != nil {
		return 0, err
	}
	run := checkRun{Name: name, HeadSHA: headSHA, Status: status, Output: checkRunOutput{Title: title, Summary: summary}}
	if status == "completed" {
		run.Conclusion = conclusion
	}
	return c.postID(ctx, http.MethodPost, p, run)
}

// checkRunUpdate is the body of an update: a check run keeps its name and
// commit.
type checkRunUpdate struct {
	Status     string         `json:"status"`
	Conclusion string         `json:"conclusion,omitempty"`
	Output     checkRunOutput `json:"output"`
}

// UpdateCheckRun changes check run id in place (PATCH, the checks: write the
// App already has; it works on a check run this App created). The conclusion
// is sent only when status is "completed". A check run that is gone is
// ErrNotFound.
func (c *Client) UpdateCheckRun(ctx context.Context, owner, repo string, checkRunID int64, status, conclusion, title, summary string) error {
	p, err := repoPath(owner, repo, "/check-runs", id(checkRunID))
	if err != nil {
		return err
	}
	run := checkRunUpdate{Status: status, Output: checkRunOutput{Title: title, Summary: summary}}
	if status == "completed" {
		run.Conclusion = conclusion
	}
	_, err = c.do(ctx, http.MethodPatch, p, nil, run, acceptJSON)
	return err
}

// CreateReview submits a review with event (for example "APPROVE") on
// commitID and returns its ID.
func (c *Client) CreateReview(ctx context.Context, owner, repo string, number int64, commitID, event string) (int64, error) {
	p, err := repoPath(owner, repo, "/pulls", id(number), "/reviews")
	if err != nil {
		return 0, err
	}
	return c.postID(ctx, http.MethodPost, p, map[string]string{"commit_id": commitID, "event": event})
}

// ListReviews returns every review on a pull request, oldest first.
func (c *Client) ListReviews(ctx context.Context, owner, repo string, number int64) ([]Review, error) {
	p, err := repoPath(owner, repo, "/pulls", id(number), "/reviews")
	if err != nil {
		return nil, err
	}
	var out []Review
	err = c.paginate(ctx, p, func(body []byte) error {
		var page []Review
		if err := decode(body, &page); err != nil {
			return err
		}
		out = append(out, page...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// DismissReview dismisses a review with message. A missing review is
// ErrNotFound; the caller decides whether that counts as done.
func (c *Client) DismissReview(ctx context.Context, owner, repo string, number, reviewID int64, message string) error {
	p, err := repoPath(owner, repo, "/pulls", id(number), "/reviews", id(reviewID), "/dismissals")
	if err != nil {
		return err
	}
	_, err = c.do(ctx, http.MethodPut, p, nil, map[string]string{"message": message, "event": "DISMISS"}, acceptJSON)
	return err
}

// errStopPaging ends a paginate early; it is not an error to the caller.
var errStopPaging = errors.New("github: stop paging")

// ListOptions selects the repositories UserRepos and InstallationRepos
// list.
type ListOptions struct {
	// Match, when not "", keeps the repositories whose full name holds it,
	// ignoring case (GitHub has no search on these lists: it is filtered
	// here, before Limit).
	Match string
	// Limit is the most names returned.
	Limit int
	// CallTimeout bounds each page's request; 0 means only ctx bounds it.
	CallTimeout time.Duration
}

// collectNames pages through path, adding the names page finds in each
// page that hold o.Match until o.Limit; truncated is true when there were
// more. On an error it also returns the names read before it.
func (c *Client) collectNames(ctx context.Context, path string, o ListOptions, page func(body []byte) ([]string, error)) (names []string, truncated bool, err error) {
	match := strings.ToLower(o.Match)
	err = c.paginateTimed(ctx, path, o.CallTimeout, func(body []byte) error {
		got, err := page(body)
		if err != nil {
			return err
		}
		for _, n := range got {
			if match != "" && !strings.Contains(strings.ToLower(n), match) {
				continue
			}
			if len(names) == o.Limit {
				truncated = true
				return errStopPaging
			}
			names = append(names, n)
		}
		return nil
	})
	if errors.Is(err, errStopPaging) {
		err = nil
	}
	return names, truncated, err
}

// UserRepos returns the full names of the repositories the token's user is
// the owner, a collaborator or an organization member of and can read
// (permissions.pull), from GET /user/repos, as o selects; truncated is true
// when there were more. For a GitHub App's user token GitHub lists only the
// repositories the App's installations reach too.
func (c *Client) UserRepos(ctx context.Context, o ListOptions) ([]string, bool, error) {
	return c.collectNames(ctx, "/user/repos", o, func(body []byte) ([]string, error) {
		var page []struct {
			FullName    string `json:"full_name"`
			Permissions struct {
				Pull bool `json:"pull"`
			} `json:"permissions"`
		}
		if err := decode(body, &page); err != nil {
			return nil, err
		}
		var out []string
		for _, r := range page {
			if r.FullName != "" && r.Permissions.Pull {
				out = append(out, r.FullName)
			}
		}
		return out, nil
	})
}

// InstallationRepos returns the full names of the repositories the client's
// App installation reaches (GET /installation/repositories), as o selects;
// truncated is true when there were more. The client must be App.Client's.
func (c *Client) InstallationRepos(ctx context.Context, o ListOptions) ([]string, bool, error) {
	return c.collectNames(ctx, "/installation/repositories", o, func(body []byte) ([]string, error) {
		var page struct {
			Repositories []struct {
				FullName string `json:"full_name"`
			} `json:"repositories"`
		}
		if err := decode(body, &page); err != nil {
			return nil, err
		}
		var out []string
		for _, r := range page.Repositories {
			if r.FullName != "" {
				out = append(out, r.FullName)
			}
		}
		return out, nil
	})
}

// fileDiffs maps the files of a pull request or compare reply.
type fileDiffs []struct {
	Filename         string `json:"filename"`
	PreviousFilename string `json:"previous_filename"`
	Status           string `json:"status"`
	Patch            string `json:"patch"`
}

func (fs fileDiffs) appendTo(out []forge.FileDiff) []forge.FileDiff {
	for _, f := range fs {
		out = append(out, forge.FileDiff{Path: f.Filename, OldPath: f.PreviousFilename, Deleted: f.Status == "removed", Patch: f.Patch})
	}
	return out
}

const (
	// maxPullFiles is GitHub's cap on the pull request files API: a pull
	// request with that many files may have more that the API doesn't list.
	maxPullFiles = 3000
	// maxCompareFiles is the compare API's cap on the files it lists.
	maxCompareFiles = 300
)

// ErrPartialDiff is returned when the platform's diff may not list every
// changed file: treating it as the whole diff would drop files silently.
var ErrPartialDiff = errors.New("github: the diff may be incomplete")

// ErrNotAncestor is returned by CompareFiles when the first commit is not an
// ancestor of the second (after a force-push or a rebase): GitHub then diffs
// from the merge base, so the files and lines it lists don't answer "what
// changed since the first commit".
var ErrNotAncestor = errors.New("github: the first commit is not an ancestor of the second")

// PullFiles lists the files of a pull request's diff at its head
// (GET /repos/{owner}/{repo}/pulls/{number}/files). Patch is empty for a
// binary file or one GitHub left out as too large. A pull request with 3000
// files or more, GitHub's cap, may be cut short: that is ErrPartialDiff.
func (c *Client) PullFiles(ctx context.Context, owner, repo string, number int64) ([]forge.FileDiff, error) {
	p, err := repoPath(owner, repo, "/pulls", id(number), "/files")
	if err != nil {
		return nil, err
	}
	var out []forge.FileDiff
	err = c.paginate(ctx, p, func(body []byte) error {
		var page fileDiffs
		if err := decode(body, &page); err != nil {
			return err
		}
		out = page.appendTo(out)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(out) >= maxPullFiles {
		return nil, fmt.Errorf("%w: the pull request has %d or more files, the most GitHub lists", ErrPartialDiff, maxPullFiles)
	}
	return out, nil
}

// CompareFiles lists the files that differ between two commits
// (GET /repos/{owner}/{repo}/compare/{from}...{to}). The files are all on the
// first page (later pages list commits), and GitHub lists at most 300 of
// them: a comparison with that many is ErrPartialDiff. A comparison whose
// first commit is not an ancestor of the second is ErrNotAncestor.
func (c *Client) CompareFiles(ctx context.Context, owner, repo, from, to string) ([]forge.FileDiff, error) {
	f, err := segment(from)
	if err != nil {
		return nil, err
	}
	t, err := segment(to)
	if err != nil {
		return nil, err
	}
	p, err := repoPath(owner, repo, "/compare/", f, "...", t)
	if err != nil {
		return nil, err
	}
	var page struct {
		Status          string `json:"status"`
		MergeBaseCommit struct {
			SHA string `json:"sha"`
		} `json:"merge_base_commit"`
		Files *fileDiffs `json:"files"`
	}
	if err := c.getJSON(ctx, p, url.Values{"per_page": {perPage}}, &page); err != nil {
		return nil, err
	}
	// The three-dot form diffs from the merge base: only when that is `from`
	// (status ahead or identical) do the files describe from..to.
	if (page.Status != "ahead" && page.Status != "identical") ||
		(page.MergeBaseCommit.SHA != "" && !strings.EqualFold(page.MergeBaseCommit.SHA, from)) {
		return nil, fmt.Errorf("%w: the comparison is %q with merge base %q", ErrNotAncestor, page.Status, page.MergeBaseCommit.SHA)
	}
	// No list at all is not an empty one: nothing says no file changed.
	if page.Files == nil {
		return nil, fmt.Errorf("%w: the comparison has no file list", ErrPartialDiff)
	}
	if len(*page.Files) >= maxCompareFiles {
		return nil, fmt.Errorf("%w: the comparison lists %d or more files, the most GitHub returns", ErrPartialDiff, maxCompareFiles)
	}
	return page.Files.appendTo(nil), nil
}

// reviewCommentJSON is one entry of a review's "comments". GitHub's line is
// the last line of the range and start_line the first.
type reviewCommentJSON struct {
	Path      string `json:"path"`
	Body      string `json:"body"`
	Line      int    `json:"line"`
	Side      string `json:"side"`
	StartLine int    `json:"start_line,omitempty"`
	StartSide string `json:"start_side,omitempty"`
}

// CreateReviewComments submits a COMMENT review on commitID that carries
// comments as inline threads on the new side of the diff, and returns the
// review's ID. A line GitHub can't anchor (outside the diff) is a 422
// *APIError and nothing is posted.
func (c *Client) CreateReviewComments(ctx context.Context, owner, repo string, number int64, commitID, body string, comments []ReviewComment) (int64, error) {
	p, err := repoPath(owner, repo, "/pulls", id(number), "/reviews")
	if err != nil {
		return 0, err
	}
	cs := make([]reviewCommentJSON, len(comments))
	for i, rc := range comments {
		cs[i] = reviewCommentJSON{Path: rc.Path, Body: rc.Body, Line: rc.Line, Side: "RIGHT"}
		if rc.EndLine > rc.Line {
			cs[i].Line, cs[i].StartLine, cs[i].StartSide = rc.EndLine, rc.Line, "RIGHT"
		}
	}
	// Sent once: a retried POST whose first attempt landed would duplicate
	// every thread.
	resp, err := c.doOnce(ctx, http.MethodPost, p, nil, map[string]any{
		"commit_id": commitID, "event": "COMMENT", "body": body, "comments": cs,
	}, acceptJSON)
	if err != nil {
		return 0, err
	}
	var out struct {
		ID int64 `json:"id"`
	}
	if err := decode(resp.body, &out); err != nil {
		return 0, err
	}
	return out.ID, nil
}

// ReplyReviewComment replies to a review comment (POST
// /pulls/{number}/comments/{commentID}/replies). A missing comment is
// ErrNotFound.
func (c *Client) ReplyReviewComment(ctx context.Context, owner, repo string, number, commentID int64, body string) error {
	p, err := repoPath(owner, repo, "/pulls", id(number), "/comments", id(commentID), "/replies")
	if err != nil {
		return err
	}
	_, err = c.do(ctx, http.MethodPost, p, nil, map[string]string{"body": body}, acceptJSON)
	return err
}

// ReactToReviewComment adds a reaction (content: eyes, +1, -1, ...) to a
// review comment as this client's identity. Reacting again with the same
// content is not an error. A missing comment is ErrNotFound.
func (c *Client) ReactToReviewComment(ctx context.Context, owner, repo string, commentID int64, content string) error {
	p, err := repoPath(owner, repo, "/pulls/comments", id(commentID), "/reactions")
	if err != nil {
		return err
	}
	_, err = c.do(ctx, http.MethodPost, p, nil, map[string]string{"content": content}, acceptJSON)
	return err
}

// ThreadResolutionRequired reports whether branch needs every review thread
// resolved before a merge: a pull_request rule of an active ruleset with
// required_review_thread_resolution, or classic protection with
// required_conversation_resolution. A branch with no classic protection (404)
// doesn't; reading it needs the Administration permission, and any other
// failure, a 403 included, is an error.
func (c *Client) ThreadResolutionRequired(ctx context.Context, owner, repo, branch string) (bool, error) {
	var required bool
	err := c.branchRules(ctx, owner, repo, branch, func(rules []branchRule) {
		for _, r := range rules {
			if r.Type == "pull_request" && r.Parameters.RequiredReviewThreadResolution {
				required = true
			}
		}
	})
	if err != nil {
		return false, err
	}
	if required {
		return true, nil
	}
	b, err := filePath(branch)
	if err != nil || b == "" {
		return false, errBadSegment
	}
	p, err := repoPath(owner, repo, "/branches", b, "/protection")
	if err != nil {
		return false, err
	}
	var out struct {
		RequiredConversationResolution *struct {
			Enabled bool `json:"enabled"`
		} `json:"required_conversation_resolution"`
	}
	err = c.getJSON(ctx, p, nil, &out)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return out.RequiredConversationResolution != nil && out.RequiredConversationResolution.Enabled, nil
}
