package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gopaytech/pergent.sh/internal/knowledge"
	"github.com/gopaytech/pergent.sh/internal/mcp"
	"github.com/gopaytech/pergent.sh/internal/store"
)

// The sources of the knowledge base: MCP servers where a model finds the docs of
// a review. A person types the address of a server, and pergent.sh sends it a
// secret, so 3 rules hold for every request that reaches a server:
//
//   - A stored header value goes only to the very URL it was saved with
//     (knowledgeEndpoint), and is stored again only together with that URL.
//   - A server that answers without the header is refused before any tool of it
//     is called (askKnowledge): it may be another team's.
//   - What went wrong is told with mcp.Reason, for who asks (errorView).

const (
	// knowledgeSaveLimit is the time for all requests of a Connect or a Save,
	// and knowledgeTestLimit for those of a Test. Closing the last session can
	// take knowledgeCloseGrace more. All stay well below the server's 60 s
	// WriteTimeout.
	knowledgeSaveLimit  = 45 * time.Second
	knowledgeTestLimit  = 30 * time.Second
	knowledgeCloseGrace = 2 * time.Second
	// knowledgeHealthTime is how far back the health of a source looks.
	knowledgeHealthTime = 7 * 24 * time.Hour

	// maxKnowledgeBody bounds a form: the names of 50 tools and a long header
	// value may not fit in maxWriteBody.
	maxKnowledgeBody        = 1 << 20
	maxKnowledgeName        = 100
	maxKnowledgeDescription = 500
	maxKnowledgeURL         = 2000
	maxKnowledgeTools       = 50
	maxToolName             = 200
	maxTeamSources          = 20 // each review and each list loads them all
	minKnowledgeSecret      = 8

	msgTeamKnowledge        = "only maintainers of this team change its knowledge base"
	msgBadKnowledgeBody     = `the body must be {"name": ..., "description": ..., "url": ..., "headerName": ..., "headerValue": ..., "tools": [{"name": ..., "checked": ...}], "teams": [...]}`
	msgBadKnowledgeConnect  = `the body must be {"id": ..., "url": ..., "headerName": ..., "headerValue": ...}`
	msgBadKnowledgeTest     = `the body must be {"id": ..., "name": ..., "description": ..., "url": ..., "headerName": ..., "headerValue": ..., "tools": [...], "teams": [...], "link": ...}`
	msgBadKnowledgeName     = "the source needs a name of at most 100 characters"
	msgKnowledgeDescription = "the description can have at most 500 characters"
	msgNoControl            = "can't hold a line break or another control character"
	msgBadKnowledgeURL      = "the URL must be an absolute http or https address of at most 2,000 characters"
	msgKnowledgeURLUser     = "the URL can't hold a user name or password"
	msgBadHeaderName        = "that is not the name of a header"
	msgLongHeaderValue      = "the header value can have at most 16 KiB"
	msgShortHeaderValue     = "the header value is too short to be a secret: use at least 8 characters"
	msgNoHeaderValue        = "type the header value"
	msgHeaderValueNewURL    = "type the header value again to use a new URL"
	msgHeaderValueAgain     = "type the header value again"
	msgKnowledgeNameTaken   = "a source with this name exists already"
	msgBadToolName          = "a tool's name can have at most 200 characters, and no control character"
	msgTooManySources       = "a team can have at most 20 sources"
	msgTeamSourceTeams      = "a team's source serves only that team"
	msgOneLink              = "paste one http or https link"
	msgServerError          = "the server answered with an error"
)

// The refusals of askKnowledge.
var (
	errOpenServer   = errors.New("this server answers without a token; make it require one")
	errUnsureServer = errors.New("could not check that this server needs the header; try again")
)

// headerNamePattern is a header name: the token of RFC 9110.
var headerNamePattern = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]{1,100}$")

// ownHeaders are the headers that pergent.sh sets itself, in lower case. So is
// every Mcp- header.
var ownHeaders = []string{"accept", "connection", "content-length", "content-type", "host", "transfer-encoding", "upgrade"}

// knowledgeScope is whose sources a request is about, and what the session may
// do with them.
type knowledgeScope struct {
	team   store.Team // with ID 0 the global sources
	role   Role
	source string // the source that the path names, or ""
}

func (sc knowledgeScope) global() bool { return sc.team.ID == 0 }

// label is how the audit log and the log name a source: a team's comes after
// the name of the team.
func (sc knowledgeScope) label(name string) string {
	if sc.global() {
		return name
	}
	return sc.team.Name + ": " + name
}

// manages reports whether the session may see and change all of k.
func (sc knowledgeScope) manages(k store.KnowledgeSource) bool {
	return sc.role == RoleAdmin || (sc.role >= RoleMaintainer && k.TeamID == sc.team.ID)
}

// errorView is whose text of an error at address the session reads. before is
// the stored source that the form edits.
func (sc knowledgeScope) errorView(address string, before store.KnowledgeSource) mcp.View {
	switch {
	case sc.role == RoleAdmin:
		return mcp.ViewAdmin
	case before.ID != "" && address == before.URL:
		return mcp.ViewSaved
	}
	return mcp.ViewNew
}

// ownReasons are the starts of the reasons of a failed read that hold nothing
// but pergent.sh's own words. A reason that is missing here is hidden, so a new
// one with a text of the server can't be shown by mistake.
var ownReasons = []string{
	"no MCP server answered at this address",
	"the server refused the header value (HTTP ",
	"no answer in 30 seconds",
	"not finished in time",
	"this tool is off now",
	"the answer is larger than 1 MiB",
	"the answer has no text",
	"the server asked for more input, which a review can't give",
	"link-local and cloud metadata addresses are refused",
	"http:// works only for internal addresses",
	"not read: the ",
	"type the header value again",
	"pergent.sh had an internal error",
}

// lastError is reason, the last error of k, as the list shows it. On a team, a
// global source shows no words of its server: they can name another team's doc.
func (sc knowledgeScope) lastError(k store.KnowledgeSource, reason string) string {
	if reason == "" || sc.global() || k.TeamID != 0 ||
		slices.ContainsFunc(ownReasons, func(own string) bool { return strings.HasPrefix(reason, own) }) {
		return reason
	}
	return msgServerError
}

// globalKnowledge serves h on the global sources (admins; the route checks it).
func (d *Dashboard) globalKnowledge(h func(http.ResponseWriter, *http.Request, knowledgeScope)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h(w, r, knowledgeScope{role: RoleAdmin, source: r.PathValue("id")})
	}
}

// teamKnowledge serves h on the sources of the request's team {id}, once the
// session may do what need says there.
func (d *Dashboard) teamKnowledge(need Role, h func(http.ResponseWriter, *http.Request, knowledgeScope)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		t, role, ok := d.teamForMsg(w, r, need, msgTeamKnowledge)
		if !ok {
			return
		}
		h(w, r, knowledgeScope{team: t, role: role, source: r.PathValue("source")})
	}
}

// --- the fields of a form ---

// isLineOrControl reports whether r is a control character or ends a line.
func isLineOrControl(r rune) bool { return unicode.IsControl(r) || r == '\u2028' || r == '\u2029' }

// secretPart is what of a header value is the secret: what comes after the
// first space ("Bearer <token>"), or the whole value.
func secretPart(value string) string {
	if _, token, ok := strings.Cut(value, " "); ok {
		return strings.TrimSpace(token)
	}
	return value
}

// checkServer trims the fields that say where the server is and checks them. It
// returns why they are refused, or "". No text holds the header value.
func (in *KnowledgeConnectInput) checkServer() string {
	in.URL, in.HeaderName = strings.TrimSpace(in.URL), strings.TrimSpace(in.HeaderName)
	u, err := url.Parse(in.URL)
	switch {
	case err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "",
		utf8.RuneCountInString(in.URL) > maxKnowledgeURL, strings.ContainsFunc(in.URL, isLineOrControl):
		return msgBadKnowledgeURL
	case u.User != nil:
		return msgKnowledgeURLUser
	case !headerNamePattern.MatchString(in.HeaderName):
		return msgBadHeaderName
	}
	if name := strings.ToLower(in.HeaderName); slices.Contains(ownHeaders, name) || strings.HasPrefix(name, "mcp-") {
		return fmt.Sprintf("pergent.sh sets the header %q itself", in.HeaderName)
	}
	if in.HeaderValue == "" {
		return ""
	}
	switch {
	case len(in.HeaderValue) > maxSecretBytes:
		return msgLongHeaderValue
	case strings.ContainsFunc(in.HeaderValue, isLineOrControl):
		return "the header value " + msgNoControl
	}
	// pergent.sh hides the value in every team's texts, and a short one would
	// hide normal words.
	in.HeaderValue = strings.TrimSpace(in.HeaderValue)
	if utf8.RuneCountInString(secretPart(in.HeaderValue)) < minKnowledgeSecret {
		return msgShortHeaderValue
	}
	return ""
}

// check trims the fields and checks what can be told without the server and the
// database. It returns why the form is refused, or "".
func (in *KnowledgeSourceInput) check(sc knowledgeScope) string {
	in.Name, in.Description = strings.TrimSpace(in.Name), strings.TrimSpace(in.Description)
	switch {
	case in.Name == "" || utf8.RuneCountInString(in.Name) > maxKnowledgeName:
		return msgBadKnowledgeName
	// The name is written into the file that the model reads.
	case strings.ContainsFunc(in.Name, isLineOrControl):
		return "the name " + msgNoControl
	case utf8.RuneCountInString(in.Description) > maxKnowledgeDescription:
		return msgKnowledgeDescription
	case strings.ContainsFunc(in.Description, isLineOrControl):
		return "the description " + msgNoControl
	}
	if msg := in.checkServer(); msg != "" {
		return msg
	}
	if len(in.Tools) > maxKnowledgeTools {
		return "a source can offer at most 50 tools"
	}
	names := map[string]bool{}
	for _, t := range in.Tools {
		// A Test puts the name in the audit log, also when the server has no
		// such tool.
		if utf8.RuneCountInString(t.Name) > maxToolName || strings.ContainsFunc(t.Name, isLineOrControl) {
			return msgBadToolName
		}
		if names[t.Name] {
			// A repository switches a tool off by its name.
			return fmt.Sprintf("the tool %q is in the list twice", t.Name)
		}
		names[t.Name] = true
	}
	if !sc.global() && len(in.Teams) > 0 {
		return msgTeamSourceTeams
	}
	slices.Sort(in.Teams)
	in.Teams = slices.Compact(in.Teams)
	return ""
}

// typedTools are the tools of the form, not checked against the server.
func (in KnowledgeSourceInput) typedTools() []knowledge.Tool {
	out := make([]knowledge.Tool, 0, len(in.Tools))
	for _, t := range in.Tools {
		out = append(out, knowledge.Tool{Name: t.Name, Checked: t.Checked})
	}
	return out
}

// savedTools are the tools that a Save asks the server for: those of the form,
// or the stored ones when it left them out. A tick was made for one server, so
// it does not count at a new URL.
func (in KnowledgeSourceInput) savedTools(before store.KnowledgeSource) []knowledge.Tool {
	if in.Tools != nil {
		return in.typedTools()
	}
	out := make([]knowledge.Tool, 0, len(before.Tools))
	for _, t := range before.Tools {
		out = append(out, knowledge.Tool{Name: t.Name, Checked: t.Checked && in.URL == before.URL})
	}
	return out
}

// offerTools returns the typed tools as they are stored, with the description
// and the input schema of the server. Of a typed one only the name and the tick
// count. One that the server no longer has, or that can't be offered, is an
// error: none is left out silently. The error text is shown to the person.
func offerTools(typed []knowledge.Tool, server []mcp.Tool) ([]knowledge.Tool, error) {
	out := make([]knowledge.Tool, 0, len(typed))
	for _, t := range typed {
		i := slices.IndexFunc(server, func(s mcp.Tool) bool { return s.Name == t.Name })
		if i < 0 {
			return nil, fmt.Errorf("the server has no tool %q", t.Name)
		}
		offered, err := knowledge.Choose(server[i], t.Checked)
		if err != nil {
			return nil, fmt.Errorf("tool %q: %w", t.Name, err)
		}
		out = append(out, offered)
	}
	return out, nil
}

// needsReconnect reports whether a tool has no input schema: v0.38.0 saved it,
// and no model gets it until a Save asks the server.
func needsReconnect(tools []knowledge.Tool) bool {
	return slices.ContainsFunc(tools, func(t knowledge.Tool) bool { return !t.Ready() })
}

// needsServer reports whether a Save of the form must ask the server. One that
// changes the name, the description or the teams, and nothing else, does not:
// the stored tools stay as they are. But when it lists the tools of a source
// that needs a reconnect, it does, because that is how a person reconnects it.
// One that changes nothing does too: it reads the server's tools again.
func (in KnowledgeSourceInput) needsServer(before store.KnowledgeSource) bool {
	if in.URL != before.URL || in.HeaderName != before.HeaderName || in.HeaderValue != "" {
		return true
	}
	if in.Tools != nil && (needsReconnect(before.Tools) ||
		!slices.EqualFunc(in.Tools, before.Tools, func(a KnowledgeToolInput, b knowledge.Tool) bool {
			return a.Name == b.Name && a.Checked == b.Checked
		})) {
		return true
	}
	return in.Name == before.Name && in.Description == before.Description && slices.Equal(in.Teams, before.Teams)
}

// --- the server ---

// knowledgeEndpoint is what the form asks: its URL and header name, with the
// value typed in it, or else the stored one. The stored value goes only to the
// URL it was saved with, compared as text: whoever may edit the source could
// else have it sent to a server of their own. before is the stored source that
// the form edits, empty for a new one. The text is why nothing may be sent, or
// "".
func (d *Dashboard) knowledgeEndpoint(in KnowledgeConnectInput, before store.KnowledgeSource) (mcp.Endpoint, string) {
	e := mcp.Endpoint{URL: in.URL, HeaderName: in.HeaderName, HeaderValue: in.HeaderValue}
	switch {
	case in.HeaderValue != "":
		return e, ""
	case before.ID == "":
		return mcp.Endpoint{}, msgNoHeaderValue
	case in.URL != before.URL:
		return mcp.Endpoint{}, msgHeaderValueNewURL
	}
	stored := before.Open(d.Auth.box.Open)
	if stored.HeaderBroken {
		return mcp.Endpoint{}, msgHeaderValueAgain
	}
	e.HeaderValue = stored.HeaderValue
	return e, ""
}

// startKnowledge does what comes before a Connect, a Test or a Save asks the
// server: it finds the header value and takes the person's one turn. ok is false
// when it answered; otherwise release ends the turn and must be deferred.
func (d *Dashboard) startKnowledge(w http.ResponseWriter, r *http.Request, in KnowledgeConnectInput, before store.KnowledgeSource) (e mcp.Endpoint, release func(), ok bool) {
	e, msg := d.knowledgeEndpoint(in, before)
	if msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return e, nil, false
	}
	release, ok = d.startModelTest(session(r).AccountID)
	if !ok {
		writeError(w, http.StatusTooManyRequests, msgTestRunning)
	}
	return e, release, ok
}

// knowledgeServer is what a server says to a client that has the header.
type knowledgeServer struct {
	info  mcp.ServerInfo
	tools []mcp.Tool
}

// askKnowledge connects and lists the tools, with the header and then without
// it. It calls no tool. When both work without the header, or it can't tell, the
// error is errOpenServer or errUnsureServer; any other error is of the request
// with the header, for mcp.Reason. ctx must have a deadline.
func (d *Dashboard) askKnowledge(ctx context.Context, e mcp.Endpoint) (knowledgeServer, error) {
	ask := func(e mcp.Endpoint) (knowledgeServer, error) {
		s, err := d.mcp.Open(ctx, e)
		if err != nil {
			return knowledgeServer{}, err
		}
		defer s.Close()
		tools, err := s.Tools(ctx)
		return knowledgeServer{info: s.Server(), tools: tools}, err
	}
	server, err := ask(e)
	if err != nil {
		return knowledgeServer{}, err
	}
	e.HeaderValue = "" // no header is sent
	if _, err = ask(e); err == nil {
		return knowledgeServer{}, errOpenServer
	}
	if needs, sure := mcp.NeedsHeader(err); !needs || !sure {
		return knowledgeServer{}, errUnsureServer
	}
	return server, nil
}

// refusedServer reports whether err, of askKnowledge, is a refusal of a server
// that answered.
func refusedServer(err error) bool {
	return errors.Is(err, errOpenServer) || errors.Is(err, errUnsureServer)
}

// logKnowledge records that a request went to the server of a form, and how it
// ended: "ok", "refused" (the server answered, but it or a tool can't be used)
// or "failed". Of the form it holds only the host, and no text of the server.
func (d *Dashboard) logKnowledge(r *http.Request, sc knowledgeScope, what, address, result string) {
	d.Log.Info("dashboard: knowledge server asked", "for", what, "team", sc.team.ID, "host", hostOfURL(address), "result", result, "by", session(r).Username)
}

// askForForm is askKnowledge for a Connect or a Save (what). ok is false when it
// answered 400 with why the server can't be used, and logged it.
func (d *Dashboard) askForForm(w http.ResponseWriter, r *http.Request, sc knowledgeScope, what string, e mcp.Endpoint, view mcp.View) (knowledgeServer, bool) {
	ctx, cancel := context.WithTimeout(r.Context(), knowledgeSaveLimit)
	defer cancel()
	server, err := d.askKnowledge(ctx, e)
	switch {
	case err == nil:
		return server, true
	case refusedServer(err):
		d.logKnowledge(r, sc, what, e.URL, "refused")
		writeError(w, http.StatusBadRequest, err.Error())
	default:
		d.logKnowledge(r, sc, what, e.URL, "failed")
		writeError(w, http.StatusBadRequest, mcp.Reason(err, view))
	}
	return knowledgeServer{}, false
}

// hostOfURL is the host and port of a source's URL, for the audit log.
func hostOfURL(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}
	return u.Host
}

// --- the stored sources ---

// storedKnowledge is the source id of the scope, empty for no ID. ok is false
// when it answered: 404 also for a source of another scope, whose value must
// not be used here.
func (d *Dashboard) storedKnowledge(w http.ResponseWriter, r *http.Request, sc knowledgeScope, id string) (store.KnowledgeSource, bool) {
	if id == "" {
		return store.KnowledgeSource{}, true
	}
	k, found, err := d.Store.KnowledgeSource(r.Context(), id)
	if err != nil {
		d.failed(w, r, "reading a knowledge source", err)
		return store.KnowledgeSource{}, false
	}
	if !found || k.TeamID != sc.team.ID {
		notFound(w)
		return store.KnowledgeSource{}, false
	}
	return k, true
}

// knowledgeViews are the sources as the session may see them.
func (d *Dashboard) knowledgeViews(ctx context.Context, sc knowledgeScope, sources []store.KnowledgeSource) ([]KnowledgeSourceView, error) {
	ids := make([]string, len(sources))
	for i, k := range sources {
		ids[i] = k.ID
	}
	health, err := d.Store.KnowledgeHealth(ctx, ids, d.now().Add(-knowledgeHealthTime))
	if err != nil {
		return nil, err
	}
	names, err := d.teamNames(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]KnowledgeSourceView, 0, len(sources))
	for _, k := range sources {
		h := health[k.ID]
		v := KnowledgeSourceView{ID: k.ID, Name: k.Name, Description: k.Description,
			HeaderBroken: k.Open(d.Auth.box.Open).HeaderBroken, Reconnect: needsReconnect(k.Tools),
			ServerName: k.ServerName, ServerVersion: k.ServerVersion,
			Tools: make([]KnowledgeToolView, 0, len(k.Tools)), Teams: []TeamRef{},
			Health: KnowledgeHealthView{Read: h.Read, Failed: h.Failed, LastError: sc.lastError(k, h.LastError)}}
		for _, t := range k.Tools {
			v.Tools = append(v.Tools, KnowledgeToolView{Name: t.Name, Description: t.Description, Checked: t.Checked})
		}
		if sc.manages(k) {
			v.URL, v.HeaderName = k.URL, k.HeaderName
			for _, id := range k.Teams {
				if name, ok := names[id]; ok { // else removed since the source was read
					v.Teams = append(v.Teams, TeamRef{ID: id, Name: name})
				}
			}
		}
		out = append(out, v)
	}
	return out, nil
}

// sameTools reports whether 2 lists of stored tools are equal. The database
// writes a schema with other spaces and in another order, so a schema is
// compared by its value.
func sameTools(a, b []knowledge.Tool) bool {
	return slices.EqualFunc(a, b, func(a, b knowledge.Tool) bool {
		same := sameJSON(a.Schema, b.Schema)
		a.Schema, b.Schema = nil, nil
		return same && reflect.DeepEqual(a, b)
	})
}

// sameJSON reports whether 2 JSON texts have the same value, or are the same
// text when one of them is none.
func sameJSON(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return bytes.Equal(a, b)
	}
	return reflect.DeepEqual(x, y)
}

// knowledgeChanges names the fields that a Save changed, for the audit log.
func knowledgeChanges(before, after store.KnowledgeSource, newValue bool) []string {
	var changed []string
	for _, f := range []struct {
		name string
		is   bool
	}{
		{"name", before.Name != after.Name},
		{"description", before.Description != after.Description},
		{"url", before.URL != after.URL},
		{"header_name", before.HeaderName != after.HeaderName},
		{"header_value", newValue},
		{"tools", !sameTools(before.Tools, after.Tools)},
		{"teams", !slices.Equal(before.Teams, after.Teams)},
	} {
		if f.is {
			changed = append(changed, f.name)
		}
	}
	return changed
}

// --- GET /api/admin/knowledge, GET /api/teams/{id}/knowledge ---

func (d *Dashboard) listKnowledge(w http.ResponseWriter, r *http.Request, sc knowledgeScope) {
	ctx := r.Context()
	read := d.Store.KnowledgeSourcesFor
	if sc.global() {
		read = d.Store.KnowledgeSources
	}
	sources, err := read(ctx, sc.team.ID)
	if err != nil {
		d.failed(w, r, "reading the knowledge sources", err)
		return
	}
	views, err := d.knowledgeViews(ctx, sc, sources)
	if err != nil {
		d.failed(w, r, "reading the knowledge sources", err)
		return
	}
	v := KnowledgeSourcesView{CanEdit: sc.role >= RoleMaintainer, Sources: []KnowledgeSourceView{}, Global: []KnowledgeSourceView{}}
	for i, k := range sources {
		if k.TeamID == sc.team.ID {
			v.Sources = append(v.Sources, views[i])
		} else {
			v.Global = append(v.Global, views[i])
		}
	}
	writeJSON(w, http.StatusOK, v)
}

// --- POST .../knowledge, PUT .../knowledge/{source} ---

// saveKnowledge adds a source, or replaces the one that the path names.
func (d *Dashboard) saveKnowledge(w http.ResponseWriter, r *http.Request, sc knowledgeScope) {
	ctx, se := r.Context(), session(r)
	var in KnowledgeSourceInput
	if err := decodeStrictLimit(r, &in, maxKnowledgeBody); err != nil || (in.ID != "" && in.ID != sc.source) {
		writeError(w, http.StatusBadRequest, msgBadKnowledgeBody)
		return
	}
	if msg := in.check(sc); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	if len(in.Teams) > 0 {
		names, err := d.teamNames(ctx)
		if err != nil {
			d.failed(w, r, "listing teams", err)
			return
		}
		if slices.ContainsFunc(in.Teams, func(id int64) bool { _, ok := names[id]; return !ok }) {
			writeError(w, http.StatusBadRequest, msgNoTeam)
			return
		}
	}
	before, ok := d.storedKnowledge(w, r, sc, sc.source)
	if !ok {
		return
	}
	added := before.ID == ""
	if added && !sc.global() {
		// 2 adds at once may pass the limit by one.
		sources, err := d.Store.KnowledgeSources(ctx, sc.team.ID)
		if err != nil {
			d.failed(w, r, "reading the knowledge sources", err)
			return
		}
		if len(sources) >= maxTeamSources {
			writeError(w, http.StatusBadRequest, msgTooManySources)
			return
		}
	}

	// The value that is stored is always the one of this URL: the typed one, or
	// the one that was read with the URL. If the store kept its own, another save
	// in between could have put a new value there, and it would then go to the old
	// URL.
	after := before
	after.TeamID, after.Name, after.Description, after.Teams = sc.team.ID, in.Name, in.Description, in.Teams
	if added || in.needsServer(before) {
		e, release, ok := d.startKnowledge(w, r, in.KnowledgeConnectInput, before)
		if !ok {
			return
		}
		defer release()
		server, ok := d.askForForm(w, r, sc, "save", e, sc.errorView(in.URL, before))
		if !ok {
			return
		}
		tools, err := offerTools(in.savedTools(before), server.tools)
		if err != nil {
			d.logKnowledge(r, sc, "save", e.URL, "refused")
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		// Before the write, which can still end in 409 or 404.
		d.logKnowledge(r, sc, "save", e.URL, "ok")
		after.URL, after.HeaderName, after.Tools = in.URL, in.HeaderName, tools
		after.ServerName, after.ServerVersion = server.info.Name, server.info.Version
		if in.HeaderValue != "" {
			after.HeaderSealed = d.Auth.box.Seal([]byte(in.HeaderValue))
		}
	}

	after.UpdatedAt = d.now()
	found, status, err := true, http.StatusOK, error(nil)
	if added {
		after.CreatedAt, status = after.UpdatedAt, http.StatusCreated
		after.ID, err = d.Store.CreateKnowledgeSource(ctx, after)
	} else {
		found, err = d.Store.UpdateKnowledgeSource(ctx, after)
	}
	if errors.Is(err, store.ErrNameTaken) {
		writeError(w, http.StatusConflict, msgKnowledgeNameTaken)
		return
	}
	if err != nil {
		d.Log.Error("dashboard: saving a knowledge source failed", "team", sc.team.ID, "source_id", before.ID, "error", d.registry.Redact(redactKey(err.Error(), in.HeaderValue)))
		writeError(w, http.StatusInternalServerError, msgWriteFailed)
		return
	}
	if !found {
		notFound(w) // removed meanwhile
		return
	}

	detail := sc.label(after.Name) + " (" + hostOfURL(after.URL) + ")"
	if added {
		d.Log.Info("dashboard: knowledge source added", "team", sc.team.ID, "source_id", after.ID, "by", se.Username)
		d.audit(ctx, se, "knowledge_source_added", "", "", detail)
	} else if changed := knowledgeChanges(before, after, in.HeaderValue != ""); len(changed) > 0 {
		d.Log.Info("dashboard: knowledge source changed", "team", sc.team.ID, "source_id", after.ID, "fields", changed, "by", se.Username)
		d.audit(ctx, se, "knowledge_source_changed", "", "", detail+" ("+strings.Join(changed, ", ")+")")
	}
	views, err := d.knowledgeViews(ctx, sc, []store.KnowledgeSource{after})
	if err != nil {
		d.failed(w, r, "reading the knowledge sources", err)
		return
	}
	writeJSON(w, status, views[0])
}

// --- DELETE .../knowledge/{source} ---

func (d *Dashboard) deleteKnowledge(w http.ResponseWriter, r *http.Request, sc knowledgeScope) {
	ctx, se := r.Context(), session(r)
	k, ok := d.storedKnowledge(w, r, sc, sc.source)
	if !ok {
		return
	}
	found, err := d.Store.DeleteKnowledgeSource(ctx, k.ID)
	if err != nil {
		d.Log.Error("dashboard: removing a knowledge source failed", "team", sc.team.ID, "source_id", k.ID, "error", err.Error())
		writeError(w, http.StatusInternalServerError, msgWriteFailed)
		return
	}
	if !found {
		notFound(w) // removed meanwhile
		return
	}
	d.Log.Info("dashboard: knowledge source removed", "team", sc.team.ID, "source_id", k.ID, "by", se.Username)
	d.audit(ctx, se, "knowledge_source_removed", "", "", sc.label(k.Name)+" ("+hostOfURL(k.URL)+")")
	w.WriteHeader(http.StatusNoContent)
}

// --- POST .../knowledge/connect ---

// connectKnowledge shows what the server of a form offers. It stores nothing.
func (d *Dashboard) connectKnowledge(w http.ResponseWriter, r *http.Request, sc knowledgeScope) {
	var in KnowledgeConnectInput
	if err := decodeStrict(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, msgBadKnowledgeConnect)
		return
	}
	if msg := in.checkServer(); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	before, ok := d.storedKnowledge(w, r, sc, in.ID)
	if !ok {
		return
	}
	e, release, ok := d.startKnowledge(w, r, in, before)
	if !ok {
		return
	}
	defer release()
	server, ok := d.askForForm(w, r, sc, "connect", e, sc.errorView(in.URL, before))
	if !ok {
		return
	}
	d.logKnowledge(r, sc, "connect", e.URL, "ok")
	v := KnowledgeConnectView{Name: server.info.Name, Version: server.info.Version, Description: server.info.Instructions,
		Tools: make([]KnowledgeConnectToolView, 0, len(server.tools))}
	for _, t := range server.tools {
		tv := KnowledgeConnectToolView{Name: t.Name, Description: t.Description, ReadOnly: t.ReadOnly, Problem: t.Problem,
			Inputs: make([]KnowledgeInputView, 0, len(t.Inputs))}
		for _, in := range t.Inputs {
			tv.Inputs = append(tv.Inputs, KnowledgeInputView{Name: in.Name, Type: in.Type, Description: in.Description, Required: in.Required})
		}
		v.Tools = append(v.Tools, tv)
	}
	writeJSON(w, http.StatusOK, v)
}

// --- POST .../knowledge/test ---

// testKnowledge reads one link as a review would, with the source and the tools
// of the form, all on. It stores nothing but an audit entry, without the text. A
// server that can't be used is a failed read, not an error.
func (d *Dashboard) testKnowledge(w http.ResponseWriter, r *http.Request, sc knowledgeScope) {
	se := session(r)
	var in KnowledgeTestInput
	if err := decodeStrictLimit(r, &in, maxKnowledgeBody); err != nil {
		writeError(w, http.StatusBadRequest, msgBadKnowledgeTest)
		return
	}
	if msg := in.check(sc); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	link := strings.TrimSpace(in.Link)
	if !slices.Equal(knowledge.Links(link, ""), []string{link}) {
		writeError(w, http.StatusBadRequest, msgOneLink)
		return
	}
	before, ok := d.storedKnowledge(w, r, sc, in.ID)
	if !ok {
		return
	}
	e, release, ok := d.startKnowledge(w, r, in.KnowledgeConnectInput, before)
	if !ok {
		return
	}
	defer release()

	start := time.Now()
	source := knowledge.Source{ID: before.ID, Name: in.Name, URL: e.URL, HeaderName: e.HeaderName, HeaderValue: e.HeaderValue, Tools: in.typedTools()}
	row, text, err := d.readTestLink(r.Context(), source, link, sc.errorView(in.URL, before))
	if err != nil {
		d.logKnowledge(r, sc, "test", e.URL, "refused")
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	row = knowledge.Redact([]knowledge.Row{row}, d.registry.Redact)[0]
	detail := sc.label(in.Name)
	if row.Tool != "" {
		detail += ", tool=" + row.Tool
	}
	d.Log.Info("dashboard: knowledge source tested", "team", sc.team.ID, "source_id", before.ID, "host", hostOfURL(e.URL), "result", string(row.Result), "by", se.Username)
	d.audit(r.Context(), se, "knowledge_tested", "", "", detail+", link="+row.Link+", result="+string(row.Result))
	writeJSON(w, http.StatusOK, KnowledgeTestView{Result: string(row.Result), Reason: row.Reason, Source: row.Source, Tool: row.Tool,
		Name: row.Name, Chars: row.Chars, Text: d.registry.Redact(text), MS: time.Since(start).Milliseconds()})
}

// readTestLink reads link with source, whose tools are as they were typed,
// after the checks that a Save does. The error is a refusal of the server or of
// a tool, for the person to read. Any other problem is in the row.
func (d *Dashboard) readTestLink(ctx context.Context, source knowledge.Source, link string, view mcp.View) (row knowledge.Row, text string, err error) {
	ctx, cancel := context.WithTimeout(ctx, knowledgeTestLimit+knowledgeCloseGrace)
	defer cancel()
	links := []string{link}
	server, err := d.askKnowledge(ctx, mcp.Endpoint{URL: source.URL, HeaderName: source.HeaderName, HeaderValue: source.HeaderValue})
	if refusedServer(err) {
		return row, "", err
	}
	if err != nil {
		// The plan still tells which tool the link is for.
		row = knowledge.NewPlan(links, []knowledge.Source{source}, nil).Rows()[0]
		row.Result, row.Reason = knowledge.ResultFailed, mcp.Reason(err, view)
		return row, "", nil
	}
	if source.Tools, err = offerTools(source.Tools, server.tools); err != nil {
		return row, "", err
	}
	row, text = d.readPlan(ctx, knowledge.NewPlan(links, []knowledge.Source{source}, nil), view)
	return row, text, nil
}
