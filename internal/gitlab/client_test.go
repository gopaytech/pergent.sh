package gitlab

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gopaytech/pergent.sh/internal/lease"
)

const testToken = "glpat-super-secret-token"

type recorded struct {
	Method string
	Path   string // escaped path
	Query  string
	Body   string
	Token  string
}

// serve starts a server; handler gets each request after it is recorded.
func serve(t *testing.T, h func(w http.ResponseWriter, r *http.Request)) (*Client, *[]recorded) {
	t.Helper()
	var mu sync.Mutex
	var reqs []recorded
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		reqs = append(reqs, recorded{r.Method, r.URL.EscapedPath(), r.URL.RawQuery, string(b), r.Header.Get("PRIVATE-TOKEN")})
		mu.Unlock()
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	c := New(srv.URL, testToken, srv.Client())
	c.sleep = func(ctx context.Context, d time.Duration) error { return nil }
	return c, &reqs
}

func jsonReply(v any) func(w http.ResponseWriter, r *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
}

func expect(t *testing.T, got recorded, method, path, query string) {
	t.Helper()
	if got.Method != method || got.Path != path || got.Query != query {
		t.Fatalf("request = %s %s ?%s, want %s %s ?%s", got.Method, got.Path, got.Query, method, path, query)
	}
	if got.Token != testToken {
		t.Fatalf("PRIVATE-TOKEN = %q", got.Token)
	}
}

func TestCurrentUser(t *testing.T) {
	c, reqs := serve(t, jsonReply(map[string]any{"id": 5, "username": "pergent-bot"}))
	u, err := c.CurrentUser(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if u.ID != 5 || u.Username != "pergent-bot" {
		t.Fatalf("user = %+v", u)
	}
	expect(t, (*reqs)[0], "GET", "/api/v4/user", "")
}

func TestBaseURLTrailingSlash(t *testing.T) {
	c, reqs := serve(t, jsonReply(map[string]any{"id": 5}))
	c2 := New(c.baseURL+"/", testToken, nil)
	c2.sleep = c.sleep
	c = c2
	if _, err := c.CurrentUser(context.Background()); err != nil {
		t.Fatal(err)
	}
	expect(t, (*reqs)[0], "GET", "/api/v4/user", "")
}

func TestGetProject(t *testing.T) {
	c, reqs := serve(t, jsonReply(map[string]any{"id": 7, "path_with_namespace": "acme/widgets", "http_url_to_repo": "https://gitlab.example.com/acme/widgets.git"}))
	p, err := c.GetProject(context.Background(), "acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	if p.ID != 7 || p.PathWithNamespace != "acme/widgets" || p.HTTPURLToRepo != "https://gitlab.example.com/acme/widgets.git" {
		t.Fatalf("project = %+v", p)
	}
	expect(t, (*reqs)[0], "GET", "/api/v4/projects/acme%2Fwidgets", "")
}

func TestGetProjectNotFound(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"404 Project Not Found"}`, 404)
	})
	_, err := c.GetProject(context.Background(), "acme/none")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestGetMergeRequest(t *testing.T) {
	c, reqs := serve(t, jsonReply(map[string]any{
		"iid": 3, "state": "opened", "sha": "abc", "target_branch": "main",
		"diff_refs": map[string]any{"base_sha": "b", "head_sha": "h", "start_sha": "s"},
	}))
	mr, err := c.GetMergeRequest(context.Background(), 7, 3)
	if err != nil {
		t.Fatal(err)
	}
	want := MergeRequest{IID: 3, State: "opened", SHA: "abc", TargetBranch: "main", DiffRefs: DiffRefs{BaseSHA: "b", HeadSHA: "h", StartSHA: "s"}}
	if mr != want {
		t.Fatalf("mr = %+v", mr)
	}
	expect(t, (*reqs)[0], "GET", "/api/v4/projects/7/merge_requests/3", "")
}

// GitLab versions whose merge request API reports work_in_progress instead of
// draft: either flag makes a draft, so a draft is never read as ready.
func TestGetMergeRequestDraftFlags(t *testing.T) {
	for name, tc := range map[string]struct {
		fields map[string]any
		want   bool
	}{
		"neither":               {map[string]any{}, false},
		"draft":                 {map[string]any{"draft": true}, true},
		"work_in_progress":      {map[string]any{"work_in_progress": true}, true},
		"both":                  {map[string]any{"draft": true, "work_in_progress": true}, true},
		"both false":            {map[string]any{"draft": false, "work_in_progress": false}, false},
		"draft false, wip true": {map[string]any{"draft": false, "work_in_progress": true}, true},
		"draft true, wip false": {map[string]any{"draft": true, "work_in_progress": false}, true},
	} {
		t.Run(name, func(t *testing.T) {
			body := map[string]any{"iid": 3, "state": "opened", "sha": "abc"}
			for k, v := range tc.fields {
				body[k] = v
			}
			c, _ := serve(t, jsonReply(body))
			mr, err := c.GetMergeRequest(context.Background(), 7, 3)
			if err != nil {
				t.Fatal(err)
			}
			if mr.Draft != tc.want {
				t.Errorf("Draft = %v, want %v", mr.Draft, tc.want)
			}
		})
	}
}

func TestGetFile(t *testing.T) {
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("be careful\n")) })
	b, ok, err := c.GetFile(context.Background(), 7, ".pergent/instructions.md", "deadbeef")
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if string(b) != "be careful\n" {
		t.Fatalf("body = %q", b)
	}
	expect(t, (*reqs)[0], "GET", "/api/v4/projects/7/repository/files/.pergent%2Finstructions.md/raw", "ref=deadbeef")
}

func TestGetFileNotFound(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "nope", 404) })
	b, ok, err := c.GetFile(context.Background(), 7, "AGENTS.md", "x")
	if err != nil || ok || b != nil {
		t.Fatalf("b=%v ok=%v err=%v", b, ok, err)
	}
}

func TestCommitSHA(t *testing.T) {
	c, reqs := serve(t, jsonReply(map[string]any{"id": "0123456789abcdef0123456789abcdef01234567", "short_id": "0123456"}))
	sha, err := c.CommitSHA(context.Background(), 7, "release/v1.0")
	if err != nil || sha != "0123456789abcdef0123456789abcdef01234567" {
		t.Fatalf("sha=%q err=%v", sha, err)
	}
	// The ref is one path segment: its slash is escaped.
	expect(t, (*reqs)[0], "GET", "/api/v4/projects/7/repository/commits/release%2Fv1.0", "")

	missing, _ := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "nope", 404) })
	if _, err := missing.CommitSHA(context.Background(), 7, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	empty, _ := serve(t, jsonReply(map[string]any{"short_id": "x"}))
	if _, err := empty.CommitSHA(context.Background(), 7, "main"); err == nil {
		t.Fatal("a reply with no commit id must be an error")
	}
}

func TestGetFileMaxIsBounded(t *testing.T) {
	big := strings.Repeat("x", 4096)
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(big)) })
	if b, ok, err := c.GetFileMax(context.Background(), 7, "a.md", "sha", 4096); err != nil || !ok || len(b) != 4096 {
		t.Fatalf("at the limit: len=%d ok=%v err=%v", len(b), ok, err)
	}
	b, ok, err := c.GetFileMax(context.Background(), 7, "a.md", "sha", 4095)
	if !errors.Is(err, ErrTooLarge) || ok || b != nil {
		t.Fatalf("over the limit: len=%d ok=%v err=%v, want ErrTooLarge", len(b), ok, err)
	}
	// An oversize file is not retried.
	var n int
	c2, _ := serve(t, func(w http.ResponseWriter, r *http.Request) { n++; _, _ = w.Write([]byte(big)) })
	_, _, _ = c2.GetFileMax(context.Background(), 7, "a.md", "sha", 10)
	if n != 1 {
		t.Fatalf("requests = %d, want 1", n)
	}
	// GetFile keeps its own, larger bound.
	if b, ok, err := c.GetFile(context.Background(), 7, "a.md", "sha"); err != nil || !ok || len(b) != 4096 {
		t.Fatalf("GetFile: len=%d ok=%v err=%v", len(b), ok, err)
	}
}

func TestListTreePaginates(t *testing.T) {
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("page") == "2" {
			_ = json.NewEncoder(w).Encode([]map[string]string{{"name": "b.md", "path": ".pergent/skills/b.md", "type": "blob"}})
			return
		}
		w.Header().Set("X-Next-Page", "2")
		_ = json.NewEncoder(w).Encode([]map[string]string{{"name": "a.md", "path": ".pergent/skills/a.md", "type": "blob"}, {"name": "dir", "path": ".pergent/skills/dir", "type": "tree"}})
	})
	got, err := c.ListTree(context.Background(), 7, ".pergent/skills", "sha1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].Name != "a.md" || got[1].Type != "tree" || got[2].Path != ".pergent/skills/b.md" {
		t.Fatalf("entries = %+v", got)
	}
	if len(*reqs) != 2 {
		t.Fatalf("requests = %d", len(*reqs))
	}
	expect(t, (*reqs)[0], "GET", "/api/v4/projects/7/repository/tree", "path=.pergent%2Fskills&per_page=100&ref=sha1")
	expect(t, (*reqs)[1], "GET", "/api/v4/projects/7/repository/tree", "page=2&path=.pergent%2Fskills&per_page=100&ref=sha1")
}

func TestListTreeNotFound(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "nope", 404) })
	got, err := c.ListTree(context.Background(), 7, ".pergent/skills", "sha1")
	if err != nil || got != nil {
		t.Fatalf("got=%v err=%v", got, err)
	}
}

func TestFindNoteMatchesAuthorAndMarker(t *testing.T) {
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("page") == "2" {
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": 40, "body": "<!-- pergent --> review", "author": map[string]any{"id": 5}},
			})
			return
		}
		w.Header().Set("X-Next-Page", "2")
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"id": 10, "body": "<!-- pergent --> impostor", "author": map[string]any{"id": 99}},
			{"id": 20, "body": "hello", "author": map[string]any{"id": 5}},
		})
	})
	id, ok, err := c.FindNote(context.Background(), 7, 3, 5, "<!-- pergent -->")
	if err != nil || !ok || id != 40 {
		t.Fatalf("id=%d ok=%v err=%v", id, ok, err)
	}
	expect(t, (*reqs)[0], "GET", "/api/v4/projects/7/merge_requests/3/notes", "per_page=100")
	expect(t, (*reqs)[1], "GET", "/api/v4/projects/7/merge_requests/3/notes", "page=2&per_page=100")
}

func TestFindNoteNone(t *testing.T) {
	c, _ := serve(t, jsonReply([]map[string]any{{"id": 10, "body": "<!-- pergent -->", "author": map[string]any{"id": 99}}}))
	id, ok, err := c.FindNote(context.Background(), 7, 3, 5, "<!-- pergent -->")
	if err != nil || ok || id != 0 {
		t.Fatalf("id=%d ok=%v err=%v", id, ok, err)
	}
}

func TestCreateNote(t *testing.T) {
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"id":123}`))
	})
	id, err := c.CreateNote(context.Background(), 7, 3, "hi")
	if err != nil || id != 123 {
		t.Fatalf("id=%d err=%v", id, err)
	}
	expect(t, (*reqs)[0], "POST", "/api/v4/projects/7/merge_requests/3/notes", "")
	if (*reqs)[0].Body != `{"body":"hi"}` {
		t.Fatalf("body = %s", (*reqs)[0].Body)
	}
}

func TestUpdateNote(t *testing.T) {
	c, reqs := serve(t, jsonReply(map[string]any{"id": 123}))
	if err := c.UpdateNote(context.Background(), 7, 3, 123, "new"); err != nil {
		t.Fatal(err)
	}
	expect(t, (*reqs)[0], "PUT", "/api/v4/projects/7/merge_requests/3/notes/123", "")
	if (*reqs)[0].Body != `{"body":"new"}` {
		t.Fatalf("body = %s", (*reqs)[0].Body)
	}
}

func TestUpdateNoteNotFound(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "gone", 404) })
	if err := c.UpdateNote(context.Background(), 7, 3, 123, "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestSetCommitStatus(t *testing.T) {
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(201); _, _ = w.Write([]byte(`{}`)) })
	if err := c.SetCommitStatus(context.Background(), 7, "abc123", StatusSuccess, "all good"); err != nil {
		t.Fatal(err)
	}
	expect(t, (*reqs)[0], "POST", "/api/v4/projects/7/statuses/abc123", "")
	var body map[string]string
	if err := json.Unmarshal([]byte((*reqs)[0].Body), &body); err != nil {
		t.Fatal(err)
	}
	if body["state"] != "success" || body["name"] != "pergent" || body["description"] != "all good" {
		t.Fatalf("body = %v", body)
	}
}

func TestSetCommitStatusOnPipeline(t *testing.T) {
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(201); _, _ = w.Write([]byte(`{}`)) })
	if err := c.SetCommitStatusOn(context.Background(), 7, "abc123", 42, StatusRunning, "running"); err != nil {
		t.Fatal(err)
	}
	var body map[string]string
	if err := json.Unmarshal([]byte((*reqs)[0].Body), &body); err != nil {
		t.Fatal(err)
	}
	if body["pipeline_id"] != "42" || body["state"] != "running" || body["name"] != "pergent" {
		t.Fatalf("body = %v", body)
	}
}

func TestSetCommitStatusTruncatesOnRuneBoundary(t *testing.T) {
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(201); _, _ = w.Write([]byte(`{}`)) })
	// 254 ASCII bytes then a 3-byte rune: byte 255 would split the rune.
	desc := strings.Repeat("a", 254) + "€€"
	if err := c.SetCommitStatus(context.Background(), 7, "abc", StatusFailed, desc); err != nil {
		t.Fatal(err)
	}
	var body map[string]string
	_ = json.Unmarshal([]byte((*reqs)[0].Body), &body)
	got := body["description"]
	if got != strings.Repeat("a", 254) {
		t.Fatalf("len=%d desc=%q", len(got), got)
	}
}

func TestApprove(t *testing.T) {
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(201); _, _ = w.Write([]byte(`{}`)) })
	if err := c.Approve(context.Background(), 7, 3, "abc"); err != nil {
		t.Fatal(err)
	}
	expect(t, (*reqs)[0], "POST", "/api/v4/projects/7/merge_requests/3/approve", "")
	if (*reqs)[0].Body != `{"sha":"abc"}` {
		t.Fatalf("body = %s", (*reqs)[0].Body)
	}
}

func TestApproveHeadMoved(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"SHA does not match HEAD of source branch"}`, 409)
	})
	if err := c.Approve(context.Background(), 7, 3, "old"); !errors.Is(err, ErrHeadMoved) {
		t.Fatalf("err = %v", err)
	}
}

func TestApprovedBy(t *testing.T) {
	c, reqs := serve(t, jsonReply(map[string]any{
		"approved": true,
		"approved_by": []map[string]any{
			{"user": map[string]any{"id": 200, "username": "pergent-approve"}},
			{"user": map[string]any{"id": 31, "username": "alice"}},
		},
	}))
	ids, err := c.ApprovedBy(context.Background(), 7, 3)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, (*reqs)[0], "GET", "/api/v4/projects/7/merge_requests/3/approvals", "")
	if len(ids) != 2 || ids[0] != 200 || ids[1] != 31 {
		t.Fatalf("ids = %v, want [200 31]", ids)
	}
}

func TestApprovedByNone(t *testing.T) {
	c, _ := serve(t, jsonReply(map[string]any{"approved_by": []any{}}))
	ids, err := c.ApprovedBy(context.Background(), 7, 3)
	if err != nil || len(ids) != 0 {
		t.Fatalf("ids = %v, %v; want none", ids, err)
	}
}

func TestApprovedByError(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, `{"message":"403 Forbidden"}`, 403) })
	if _, err := c.ApprovedBy(context.Background(), 7, 3); err == nil {
		t.Fatal("want an error for a 403")
	}
}

func TestUnapprove(t *testing.T) {
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(201); _, _ = w.Write([]byte(`{}`)) })
	if err := c.Unapprove(context.Background(), 7, 3); err != nil {
		t.Fatal(err)
	}
	expect(t, (*reqs)[0], "POST", "/api/v4/projects/7/merge_requests/3/unapprove", "")
}

func TestUnapproveNotApproved(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "404 Not Found", 404) })
	if err := c.Unapprove(context.Background(), 7, 3); err != nil {
		t.Fatalf("err = %v", err)
	}
}

func hookBody(t *testing.T, raw string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestEnsureHookCreates(t *testing.T) {
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "GET" {
			_, _ = w.Write([]byte(`[{"id":1,"url":"https://other.example.com/x"}]`))
			return
		}
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"id":55,"url":"https://pergent.example.com/webhook"}`))
	})
	h, err := c.EnsureHook(context.Background(), 7, "https://pergent.example.com/webhook", "s3cret")
	if err != nil || h.ID != 55 || h.AlertStatus != "" {
		t.Fatalf("hook=%+v err=%v", h, err)
	}
	expect(t, (*reqs)[0], "GET", "/api/v4/projects/7/hooks", "per_page=100")
	expect(t, (*reqs)[1], "POST", "/api/v4/projects/7/hooks", "")
	b := hookBody(t, (*reqs)[1].Body)
	if b["url"] != "https://pergent.example.com/webhook" || b["token"] != "s3cret" ||
		b["merge_requests_events"] != true || b["note_events"] != true || b["push_events"] != false || b["enable_ssl_verification"] != true {
		t.Fatalf("body = %v", b)
	}
}

func TestEnsureHookUpdatesExisting(t *testing.T) {
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "GET" {
			_, _ = w.Write([]byte(`[{"id":1,"url":"https://other.example.com/x"},{"id":9,"url":"https://pergent.example.com/webhook"}]`))
			return
		}
		_, _ = w.Write([]byte(`{"id":9}`))
	})
	h, err := c.EnsureHook(context.Background(), 7, "https://pergent.example.com/webhook", "s3cret")
	if err != nil || h.ID != 9 {
		t.Fatalf("hook=%+v err=%v", h, err)
	}
	if len(*reqs) != 2 {
		t.Fatalf("requests = %d", len(*reqs))
	}
	expect(t, (*reqs)[1], "PUT", "/api/v4/projects/7/hooks/9", "")
	b := hookBody(t, (*reqs)[1].Body)
	if b["token"] != "s3cret" || b["merge_requests_events"] != true || b["note_events"] != true || b["push_events"] != false || b["enable_ssl_verification"] != true {
		t.Fatalf("body = %v", b)
	}
}

func TestDeleteHook(t *testing.T) {
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	if err := c.DeleteHook(context.Background(), 7, 9); err != nil {
		t.Fatal(err)
	}
	expect(t, (*reqs)[0], "DELETE", "/api/v4/projects/7/hooks/9", "")
}

func TestDeleteHookNotFound(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "nope", 404) })
	if err := c.DeleteHook(context.Background(), 7, 9); err != nil {
		t.Fatalf("err = %v", err)
	}
}

func TestCreateDeployToken(t *testing.T) {
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"id":31,"username":"gitlab+deploy-token-31","token":"gldt-abc","expires_at":"2026-11-29T12:00:00.000Z"}`))
	})
	exp := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	dt, err := c.CreateDeployToken(context.Background(), 7, "pergent", exp)
	if err != nil {
		t.Fatal(err)
	}
	if dt.ID != 31 || dt.Username != "gitlab+deploy-token-31" || dt.Token != "gldt-abc" || !dt.ExpiresAt.Equal(exp) {
		t.Fatalf("token = %+v", dt)
	}
	expect(t, (*reqs)[0], "POST", "/api/v4/projects/7/deploy_tokens", "")
	b := hookBody(t, (*reqs)[0].Body)
	scopes, _ := b["scopes"].([]any)
	if b["name"] != "pergent" || b["expires_at"] != "2026-11-29T12:00:00Z" || len(scopes) != 1 || scopes[0] != "read_repository" {
		t.Fatalf("body = %v", b)
	}
}

func TestDeleteDeployToken(t *testing.T) {
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	if err := c.DeleteDeployToken(context.Background(), 7, 31); err != nil {
		t.Fatal(err)
	}
	expect(t, (*reqs)[0], "DELETE", "/api/v4/projects/7/deploy_tokens/31", "")
}

func TestDeleteDeployTokenNotFound(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "nope", 404) })
	if err := c.DeleteDeployToken(context.Background(), 7, 31); err != nil {
		t.Fatalf("err = %v", err)
	}
}

func TestRetryOn503ThenSuccess(t *testing.T) {
	n := 0
	var slept []time.Duration
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) {
		n++
		if n < 3 {
			http.Error(w, "unavailable", 503)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":5,"username":"bot"}`))
	})
	c.sleep = func(ctx context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	u, err := c.CurrentUser(context.Background())
	if err != nil || u.ID != 5 {
		t.Fatalf("u=%+v err=%v", u, err)
	}
	if len(*reqs) != 3 {
		t.Fatalf("requests = %d", len(*reqs))
	}
	if len(slept) != 2 || slept[0] != time.Second || slept[1] != 2*time.Second {
		t.Fatalf("slept = %v", slept)
	}
}

func TestRetryResendsBody(t *testing.T) {
	n := 0
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) {
		n++
		if n == 1 {
			http.Error(w, "x", 502)
			return
		}
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"id":1}`))
	})
	if _, err := c.CreateNote(context.Background(), 7, 3, "hi"); err != nil {
		t.Fatal(err)
	}
	if (*reqs)[1].Body != `{"body":"hi"}` {
		t.Fatalf("retry body = %q", (*reqs)[1].Body)
	}
}

func TestRetryGivesUpAfterThree(t *testing.T) {
	var slept []time.Duration
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "down", 500) })
	c.sleep = func(ctx context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	_, err := c.CurrentUser(context.Background())
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 500 {
		t.Fatalf("err = %v", err)
	}
	if len(*reqs) != 4 {
		t.Fatalf("requests = %d", len(*reqs))
	}
	if len(slept) != 3 || slept[0] != time.Second || slept[1] != 2*time.Second || slept[2] != 4*time.Second {
		t.Fatalf("slept = %v", slept)
	}
}

func TestRetryAfterHonoredAndCapped(t *testing.T) {
	n := 0
	var slept []time.Duration
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		n++
		switch n {
		case 1:
			w.Header().Set("Retry-After", "7")
			http.Error(w, "slow down", 429)
		case 2:
			w.Header().Set("Retry-After", "600")
			http.Error(w, "slow down", 429)
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":5}`))
		}
	})
	c.sleep = func(ctx context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	if _, err := c.CurrentUser(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(slept) != 2 || slept[0] != 7*time.Second || slept[1] != 30*time.Second {
		t.Fatalf("slept = %v", slept)
	}
}

func TestRetryOnConnectionError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close() // connection refused
	c := New(url, testToken, nil)
	calls := 0
	c.sleep = func(ctx context.Context, d time.Duration) error { calls++; return nil }
	_, err := c.CurrentUser(context.Background())
	if err == nil {
		t.Fatal("expected error")
	}
	if calls != 3 {
		t.Fatalf("sleeps = %d", calls)
	}
	if strings.Contains(err.Error(), testToken) {
		t.Fatalf("error contains token: %v", err)
	}
}

func TestNoRetryOn400(t *testing.T) {
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, `{"message":"bad"}`, 400) })
	_, err := c.CurrentUser(context.Background())
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 400 {
		t.Fatalf("err = %v", err)
	}
	if len(*reqs) != 1 {
		t.Fatalf("requests = %d", len(*reqs))
	}
}

func TestRetryStopsOnContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "down", 503) })
	c.sleep = func(ctx context.Context, d time.Duration) error { cancel(); return ctx.Err() }
	_, err := c.CurrentUser(ctx)
	if err == nil {
		t.Fatal("expected error")
	}
	if len(*reqs) != 1 {
		t.Fatalf("requests = %d", len(*reqs))
	}
}

// GitLab (or a proxy in front of it) echoing the token in an error body must
// not put it in the error, even where the stored body is cut at 4096 bytes.
func TestAPIErrorNeverContainsToken(t *testing.T) {
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) {
		tok := r.Header.Get("PRIVATE-TOKEN")
		// The second copy straddles the 4096-byte cut.
		pad := strings.Repeat("x", storedBody-len("echo: ")-len(tok)-len(tok)/2)
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, "echo: "+tok+pad+tok)
	})
	_, err := c.CurrentUser(context.Background())
	if err == nil {
		t.Fatal("expected error")
	}
	if len(*reqs) == 0 || (*reqs)[0].Token != testToken {
		t.Fatal("the server didn't see the token, so the test proves nothing")
	}
	var ae *APIError
	if !errors.As(err, &ae) {
		t.Fatalf("err = %T %v, want *APIError", err, err)
	}
	half := testToken[:len(testToken)/2]
	for name, text := range map[string]string{"err.Error()": err.Error(), "APIError.Body": ae.Body} {
		if strings.Contains(text, testToken) || strings.Contains(text, half) {
			t.Errorf("%s contains (part of) the token, ending %q", name, text[max(0, len(text)-40):])
		}
	}
	if !strings.Contains(ae.Body, "echo: ***") {
		t.Errorf("body = %q, want the token masked", ae.Body[:40])
	}
}

// The token travels in a header Go forwards on every redirect, so a redirect
// to another host (or port) is refused and nothing reaches that host.
func TestRedirectToAnotherHostRefused(t *testing.T) {
	var leaked []string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked = append(leaked, r.Header.Get("PRIVATE-TOKEN"))
		_, _ = io.WriteString(w, `{"id":1}`)
	}))
	t.Cleanup(other.Close)
	for _, client := range []struct {
		name string
		hc   func(srv *httptest.Server) *http.Client
	}{
		{"given client", func(srv *httptest.Server) *http.Client { return srv.Client() }},
		{"default client", func(*httptest.Server) *http.Client { return nil }},
	} {
		t.Run(client.name, func(t *testing.T) {
			leaked = nil
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, other.URL+"/api/v4/user", http.StatusFound)
			}))
			t.Cleanup(srv.Close)
			hc := client.hc(srv)
			c := New(srv.URL, testToken, hc)
			slept := 0
			c.sleep = func(context.Context, time.Duration) error { slept++; return nil }
			_, err := c.CurrentUser(context.Background())
			if err == nil {
				t.Fatal("followed a redirect to another host")
			}
			if len(leaked) != 0 {
				t.Fatalf("the other host got %d requests", len(leaked))
			}
			if strings.Contains(err.Error(), testToken) || !strings.Contains(err.Error(), "redirect") {
				t.Errorf("err = %v", err)
			}
			if slept != 0 {
				t.Errorf("retried a refused redirect %d times", slept)
			}
			if hc != nil && hc.CheckRedirect != nil {
				t.Error("New changed the caller's http.Client")
			}
		})
	}
}

// A redirect on the same host is followed, with the token.
func TestRedirectOnSameHostFollowed(t *testing.T) {
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v4/user" {
			http.Redirect(w, r, "/api/v4/user/moved", http.StatusMovedPermanently)
			return
		}
		jsonReply(map[string]any{"id": 5, "username": "bot"})(w, r)
	})
	u, err := c.CurrentUser(context.Background())
	if err != nil || u.ID != 5 {
		t.Fatalf("CurrentUser = %+v, %v", u, err)
	}
	if len(*reqs) != 2 || (*reqs)[1].Token != testToken {
		t.Fatalf("requests = %+v", *reqs)
	}
}

func TestAPIErrorTruncatesBody(t *testing.T) {
	e := &APIError{Status: 500, Body: strings.Repeat("x", 1000)}
	msg := e.Error()
	if !strings.Contains(msg, "500") {
		t.Fatalf("msg = %s", msg)
	}
	if len(msg) > 300 {
		t.Fatalf("message too long: %d", len(msg))
	}
}

func TestMalformedJSONErrorHasNoToken(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("not json")) })
	_, err := c.CurrentUser(context.Background())
	if err == nil || strings.Contains(err.Error(), testToken) {
		t.Fatalf("err = %v", err)
	}
}

func TestApprovalRules(t *testing.T) {
	c, reqs := serve(t, jsonReply([]map[string]any{{
		"rule_type": "regular", "approvals_required": 2, "applies_to_all_protected_branches": false,
		"protected_branches": []map[string]any{{"name": "main"}},
	}}))
	rules, err := c.ApprovalRules(context.Background(), 7)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, (*reqs)[0], http.MethodGet, "/api/v4/projects/7/approval_rules", "per_page=100")
	if len(rules) != 1 || rules[0].RuleType != "regular" || rules[0].ApprovalsRequired != 2 ||
		len(rules[0].ProtectedBranches) != 1 || rules[0].ProtectedBranches[0].Name != "main" {
		t.Errorf("rules = %+v", rules)
	}
}

func TestApprovalsBeforeMerge(t *testing.T) {
	c, reqs := serve(t, jsonReply(map[string]any{"approvals_before_merge": 2}))
	n, err := c.ApprovalsBeforeMerge(context.Background(), 7)
	if err != nil || n != 2 {
		t.Fatalf("ApprovalsBeforeMerge = %d, %v", n, err)
	}
	expect(t, (*reqs)[0], http.MethodGet, "/api/v4/projects/7/approvals", "")
}

func TestProtectedBranches(t *testing.T) {
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "" {
			w.Header().Set("X-Next-Page", "2")
			jsonReply([]map[string]any{{"name": "main*", "push_access_levels": []map[string]any{{"access_level": 30}}}})(w, r)
			return
		}
		jsonReply([]map[string]any{{"name": "*", "push_access_levels": []map[string]any{{"access_level": 40}}}})(w, r)
	})
	all, err := c.ProtectedBranches(context.Background(), 7)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, (*reqs)[0], http.MethodGet, "/api/v4/projects/7/protected_branches", "per_page=100")
	if len(all) != 2 || all[0].Name != "main*" || all[0].PushAccessLevels[0].AccessLevel != 30 ||
		all[1].Name != "*" || all[1].PushAccessLevels[0].AccessLevel != 40 {
		t.Errorf("protected branches = %+v", all)
	}

	c, _ = serve(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message":"403 Forbidden"}`, http.StatusForbidden)
	})
	if _, err := c.ProtectedBranches(context.Background(), 7); err == nil {
		t.Error("a 403 was not an error")
	}
}

func TestProjectPipelineFlag(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want *bool
	}{
		{"absent", `{"id":7}`, nil},
		{"false", `{"id":7,"only_allow_merge_if_pipeline_succeeds":false}`, ptrBool(false)},
		{"true", `{"id":7,"only_allow_merge_if_pipeline_succeeds":true}`, ptrBool(true)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := serve(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, tc.body) })
			p, err := c.GetProject(context.Background(), "7")
			if err != nil {
				t.Fatal(err)
			}
			got := p.OnlyAllowMergeIfPipelineSucceeds
			if (got == nil) != (tc.want == nil) || (got != nil && *got != *tc.want) {
				t.Errorf("OnlyAllowMergeIfPipelineSucceeds = %s; want %s", fmtBool(got), fmtBool(tc.want))
			}
		})
	}
}

func ptrBool(b bool) *bool { return &b }

func fmtBool(b *bool) string {
	if b == nil {
		return "absent"
	}
	if *b {
		return "true"
	}
	return "false"
}

// A user's OAuth token travels as a Bearer token, never as PRIVATE-TOKEN.
func TestNewOAuthSendsBearer(t *testing.T) {
	var auth, private string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, private = r.Header.Get("Authorization"), r.Header.Get("PRIVATE-TOKEN")
		jsonReply(map[string]any{"id": 9, "username": "alice"})(w, r)
	}))
	t.Cleanup(srv.Close)
	c := NewOAuth(srv.URL, "oauth-user-token", srv.Client())
	u, err := c.CurrentUser(context.Background())
	if err != nil || u.ID != 9 || u.Username != "alice" {
		t.Fatalf("CurrentUser = %+v, %v", u, err)
	}
	if auth != "Bearer oauth-user-token" || private != "" {
		t.Fatalf("Authorization = %q, PRIVATE-TOKEN = %q", auth, private)
	}
}

// HasMemberAccess asks the project listing, which counts shares, narrowed
// to the one project ID.
func TestHasMemberAccess(t *testing.T) {
	c, reqs := serve(t, jsonReply([]map[string]any{{"id": 7, "path_with_namespace": "acme/widgets"}}))
	ok, err := c.HasMemberAccess(context.Background(), 7, 20)
	if err != nil || !ok {
		t.Fatalf("HasMemberAccess = %v, %v; want true", ok, err)
	}
	expect(t, (*reqs)[0], "GET", "/api/v4/projects", "id_after=6&id_before=8&min_access_level=20&simple=true")

	// Another project in the answer is not this one.
	c, _ = serve(t, jsonReply([]map[string]any{{"id": 8, "path_with_namespace": "acme/other"}}))
	if ok, err := c.HasMemberAccess(context.Background(), 7, 20); err != nil || ok {
		t.Fatalf("HasMemberAccess with another project = %v, %v; want false", ok, err)
	}
	c, _ = serve(t, jsonReply([]map[string]any{}))
	if ok, err := c.HasMemberAccess(context.Background(), 7, 20); err != nil || ok {
		t.Fatalf("HasMemberAccess with none = %v, %v; want false", ok, err)
	}
}

func TestProjectPathsPaginatesWithMinAccessLevel(t *testing.T) {
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("page") == "2" {
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 3, "path_with_namespace": "acme/payments"}})
			return
		}
		w.Header().Set("X-Next-Page", "2")
		_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 1, "path_with_namespace": "acme/widgets"}, {"id": 2}})
	})
	got, truncated, err := c.ProjectPaths(context.Background(), ProjectListOptions{MinAccessLevel: 40, Limit: 10})
	if err != nil || truncated {
		t.Fatalf("truncated=%v err=%v", truncated, err)
	}
	if strings.Join(got, ",") != "acme/widgets,acme/payments" {
		t.Fatalf("paths = %v", got)
	}
	expect(t, (*reqs)[0], "GET", "/api/v4/projects", "min_access_level=40&per_page=100&simple=true")
	expect(t, (*reqs)[1], "GET", "/api/v4/projects", "min_access_level=40&page=2&per_page=100&simple=true")
}

// ProjectPage reads the one page asked for, in ID order, and says whether
// GitLab names a later one.
func TestProjectPage(t *testing.T) {
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Next-Page", "3")
		_ = json.NewEncoder(w).Encode([]map[string]any{{"path_with_namespace": "acme/a"}, {"id": 2}, {"path_with_namespace": "acme/b"}})
	})
	got, more, err := c.ProjectPage(context.Background(), ProjectPageOptions{MinAccessLevel: 40, Page: 2, PerPage: 50})
	if err != nil || !more || strings.Join(got, ",") != "acme/a,acme/b" {
		t.Fatalf("got=%v more=%v err=%v", got, more, err)
	}
	if len(*reqs) != 1 {
		t.Fatalf("requests = %d, want 1", len(*reqs))
	}
	expect(t, (*reqs)[0], "GET", "/api/v4/projects", "min_access_level=40&order_by=id&page=2&per_page=50&simple=true&sort=asc")

	// The last page names no next one; a search goes to GitLab.
	c, reqs = serve(t, jsonReply([]map[string]any{{"path_with_namespace": "acme/widgets"}}))
	got, more, err = c.ProjectPage(context.Background(), ProjectPageOptions{MinAccessLevel: 40, Search: "wid gets", Page: 1, PerPage: 50})
	if err != nil || more || len(got) != 1 {
		t.Fatalf("got=%v more=%v err=%v", got, more, err)
	}
	expect(t, (*reqs)[0], "GET", "/api/v4/projects",
		"min_access_level=40&order_by=id&page=1&per_page=50&search=wid+gets&search_namespaces=true&simple=true&sort=asc")
}

func TestProjectPageError(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, `{"message":"400 Bad request"}`, 400) })
	if got, more, err := c.ProjectPage(context.Background(), ProjectPageOptions{MinAccessLevel: 40, Page: 1, PerPage: 50}); err == nil || got != nil || more {
		t.Fatalf("got=%v more=%v err=%v; want an error", got, more, err)
	}
}

func TestProjectPathsSearch(t *testing.T) {
	c, reqs := serve(t, jsonReply([]map[string]any{{"path_with_namespace": "acme/widgets"}}))
	if _, _, err := c.ProjectPaths(context.Background(), ProjectListOptions{MinAccessLevel: 20, Search: "wid gets", Limit: 10}); err != nil {
		t.Fatal(err)
	}
	expect(t, (*reqs)[0], "GET", "/api/v4/projects",
		"min_access_level=20&per_page=100&search=wid+gets&search_namespaces=true&simple=true")
}

func TestProjectPathsStopsAtLimit(t *testing.T) {
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Next-Page", "2")
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"path_with_namespace": "acme/a"}, {"path_with_namespace": "acme/b"}, {"path_with_namespace": "acme/c"}})
	})
	got, truncated, err := c.ProjectPaths(context.Background(), ProjectListOptions{MinAccessLevel: 20, Limit: 2})
	if err != nil || !truncated || len(got) != 2 {
		t.Fatalf("got=%v truncated=%v err=%v", got, truncated, err)
	}
	if len(*reqs) != 1 {
		t.Fatalf("requests = %d, want 1", len(*reqs))
	}
}

// Each page has its own deadline; a failed page returns the pages read
// before it with the error.
func TestProjectPathsPageTimeoutKeepsWhatWasRead(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("page") == "2" {
			<-r.Context().Done()
			return
		}
		w.Header().Set("X-Next-Page", "2")
		_ = json.NewEncoder(w).Encode([]map[string]any{{"path_with_namespace": "acme/a"}})
	})
	start := time.Now()
	got, _, err := c.ProjectPaths(context.Background(), ProjectListOptions{MinAccessLevel: 20, Limit: 10,
		CallTimeout: 100 * time.Millisecond})
	if err == nil || strings.Join(got, ",") != "acme/a" {
		t.Fatalf("got=%v err=%v", got, err)
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("took %v", time.Since(start))
	}
}

// A hook made before commands existed has no note events; reconcile's PUT
// switches them on (the request carries the full config).
func TestEnsureHookNoteEvents(t *testing.T) {
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "GET" {
			_, _ = w.Write([]byte(`[{"id":9,"url":"https://pergent.example.com/webhook","merge_requests_events":true,"note_events":false}]`))
			return
		}
		_, _ = w.Write([]byte(`{"id":9}`))
	})
	if _, err := c.EnsureHook(context.Background(), 7, "https://pergent.example.com/webhook", "s3cret"); err != nil {
		t.Fatal(err)
	}
	expect(t, (*reqs)[1], "PUT", "/api/v4/projects/7/hooks/9", "")
	if b := hookBody(t, (*reqs)[1].Body); b["note_events"] != true || b["merge_requests_events"] != true {
		t.Fatalf("body = %v", b)
	}
}

func TestAwardNoteEmoji(t *testing.T) {
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"id":1,"name":"eyes"}`))
	})
	if err := c.AwardNoteEmoji(context.Background(), 7, 3, 55, "eyes"); err != nil {
		t.Fatal(err)
	}
	expect(t, (*reqs)[0], "POST", "/api/v4/projects/7/merge_requests/3/notes/55/award_emoji", "")
	if b := hookBody(t, (*reqs)[0].Body); len(b) != 1 || b["name"] != "eyes" {
		t.Fatalf("body = %v", b)
	}
}

func TestAwardNoteEmojiNoteGone(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, `{"message":"404 Not found"}`, 404) })
	if err := c.AwardNoteEmoji(context.Background(), 7, 3, 55, "eyes"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestMemberAccessLevel(t *testing.T) {
	c, reqs := serve(t, jsonReply(map[string]any{"id": 12, "username": "dev", "access_level": 30, "state": "active"}))
	n, err := c.MemberAccessLevel(context.Background(), 7, 12)
	if err != nil || n != 30 {
		t.Fatalf("level=%d err=%v", n, err)
	}
	expect(t, (*reqs)[0], "GET", "/api/v4/projects/7/members/all/12", "")
}

// Only an active member counts: a blocked or deactivated user, one awaiting
// admission (user cap) or one whose membership has expired has no access,
// whatever level GitLab still lists.
func TestMemberAccessLevelOnlyActive(t *testing.T) {
	tomorrow := time.Now().UTC().AddDate(0, 0, 1).Format("2006-01-02")
	yesterday := time.Now().UTC().AddDate(0, 0, -1).Format("2006-01-02")
	for _, tc := range []struct {
		name string
		m    map[string]any
		want int
	}{
		{"active", map[string]any{"state": "active"}, 40},
		{"active membership", map[string]any{"state": "active", "membership_state": "active"}, 40},
		{"expires later", map[string]any{"state": "active", "expires_at": tomorrow}, 40},
		{"no expiry (null)", map[string]any{"state": "active", "expires_at": nil}, 40},
		{"no state", map[string]any{}, 0},
		{"blocked", map[string]any{"state": "blocked"}, 0},
		{"deactivated", map[string]any{"state": "deactivated"}, 0},
		{"awaiting", map[string]any{"state": "active", "membership_state": "awaiting"}, 0},
		{"expired", map[string]any{"state": "active", "expires_at": yesterday}, 0},
		{"expires today", map[string]any{"state": "active", "expires_at": time.Now().UTC().Format("2006-01-02")}, 0},
		{"unreadable expiry", map[string]any{"state": "active", "expires_at": "someday"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := map[string]any{"id": 12, "access_level": 40}
			for k, v := range tc.m {
				m[k] = v
			}
			c, _ := serve(t, jsonReply(m))
			n, err := c.MemberAccessLevel(context.Background(), 7, 12)
			if err != nil || n != tc.want {
				t.Fatalf("level=%d err=%v, want %d", n, err, tc.want)
			}
		})
	}
}

func TestMemberAccessLevelNotAMember(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, `{"message":"404 Not found"}`, 404) })
	n, err := c.MemberAccessLevel(context.Background(), 7, 12)
	if err != nil || n != 0 {
		t.Fatalf("level=%d err=%v", n, err)
	}
}

func TestMemberAccessLevelError(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, `{"message":"403 Forbidden"}`, 403) })
	if _, err := c.MemberAccessLevel(context.Background(), 7, 12); err == nil {
		t.Fatal("err = nil, want the 403")
	}
}

func TestUserIsBot(t *testing.T) {
	for _, tc := range []struct {
		name    string
		body    map[string]any
		want    bool
		unknown bool // ErrBotUnknown: it can't say whether the user is a bot
	}{
		{"a bot", map[string]any{"id": 12, "username": "project_7_bot", "bot": true}, true, false},
		{"a person", map[string]any{"id": 12, "username": "dev", "bot": false}, false, false},
		// The attribute wins over the username.
		{"a person named like a bot", map[string]any{"id": 12, "username": "project_7_bot", "bot": false}, false, false},
		// No attribute: the username says it, or nothing does.
		{"no attribute, a person's username", map[string]any{"id": 12, "username": "dev"}, false, true},
		{"a null attribute", map[string]any{"id": 12, "username": "dev", "bot": nil}, false, true},
		{"no attribute, no username", map[string]any{"id": 12}, false, true},
		{"project token bot", map[string]any{"id": 12, "username": "project_7_bot"}, true, false},
		{"project token bot, numbered", map[string]any{"id": 12, "username": "project_7_bot3"}, true, false},
		{"project token bot, hashed", map[string]any{"id": 12, "username": "project_7_bot_0a1b2c3d"}, true, false},
		{"group token bot", map[string]any{"id": 12, "username": "group_42_bot_9f8e"}, true, false},
		{"service account", map[string]any{"id": 12, "username": "service_account_6018816a18e515214e0c34c2b33523fc"}, true, false},
		{"group service account", map[string]any{"id": 12, "username": "service_account_group_42_abcd"}, true, false},
		{"case is ignored", map[string]any{"id": 12, "username": "Project_7_BOT"}, true, false},
		{"no project ID", map[string]any{"id": 12, "username": "project_bot"}, false, true},
		{"not at the start", map[string]any{"id": 12, "username": "my_project_7_bot"}, false, true},
		{"group with no ID", map[string]any{"id": 12, "username": "group_x_bot"}, false, true},
	} {
		c, reqs := serve(t, jsonReply(tc.body))
		got, err := c.UserIsBot(context.Background(), 12)
		if got != tc.want || errors.Is(err, ErrBotUnknown) != tc.unknown || (err != nil && !tc.unknown) {
			t.Errorf("%s: bot=%v err=%v, want %v (unknown %v)", tc.name, got, err, tc.want, tc.unknown)
		}
		expect(t, (*reqs)[0], "GET", "/api/v4/users/12", "")
	}
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, `{"message":"404 User Not Found"}`, 404) })
	if _, err := c.UserIsBot(context.Background(), 12); !errors.Is(err, ErrNotFound) || errors.Is(err, ErrBotUnknown) {
		t.Errorf("unknown user: err = %v, want ErrNotFound", err)
	}
	c, _ = serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, `{"message":"403 Forbidden"}`, 403) })
	if _, err := c.UserIsBot(context.Background(), 12); err == nil || errors.Is(err, ErrBotUnknown) {
		t.Errorf("a 403: err = %v, want a request error", err)
	}
}

// GitLab answers 404 "has already been taken" when the emoji is already on the
// note: the reaction is there, so a retry is a success.
func TestAwardNoteEmojiAlreadyAwarded(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"404 Award Emoji Name has already been taken"}`, 404)
	})
	if err := c.AwardNoteEmoji(context.Background(), 7, 3, 55, "eyes"); err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
}

// diffsServer answers /diffs with files and the merge request itself with
// changes_count.
func diffsServer(t *testing.T, files []map[string]any, changesCount any) (*Client, *[]recorded) {
	t.Helper()
	return serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !strings.HasSuffix(r.URL.Path, "/diffs") {
			_ = json.NewEncoder(w).Encode(map[string]any{"iid": 3, "changes_count": changesCount})
			return
		}
		_ = json.NewEncoder(w).Encode(files)
	})
}

func TestMergeRequestDiffs(t *testing.T) {
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !strings.HasSuffix(r.URL.Path, "/diffs") {
			_ = json.NewEncoder(w).Encode(map[string]any{"iid": 3, "changes_count": "3"})
			return
		}
		if r.URL.Query().Get("page") == "2" {
			_ = json.NewEncoder(w).Encode([]map[string]any{{"old_path": "gone.go", "new_path": "gone.go", "deleted_file": true, "diff": "@@ -1 +0,0 @@\n-x\n"}})
			return
		}
		w.Header().Set("X-Next-Page", "2")
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"old_path": "old.go", "new_path": "new.go", "diff": "@@ -1 +1 @@\n-a\n+b\n", "renamed_file": true},
			{"old_path": "img.png", "new_path": "img.png", "diff": ""},
		})
	})
	got, err := c.MergeRequestDiffs(context.Background(), 7, 3)
	if err != nil {
		t.Fatal(err)
	}
	want := []Diff{
		{OldPath: "old.go", NewPath: "new.go", Diff: "@@ -1 +1 @@\n-a\n+b\n"},
		{OldPath: "img.png", NewPath: "img.png"},
		{OldPath: "gone.go", NewPath: "gone.go", DeletedFile: true, Diff: "@@ -1 +0,0 @@\n-x\n"},
	}
	if len(got) != len(want) {
		t.Fatalf("diffs = %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("diff %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	if len(*reqs) != 3 {
		t.Fatalf("requests = %d", len(*reqs))
	}
	expect(t, (*reqs)[0], "GET", "/api/v4/projects/7/merge_requests/3/diffs", "per_page=100")
	expect(t, (*reqs)[1], "GET", "/api/v4/projects/7/merge_requests/3/diffs", "page=2&per_page=100")
	// The list is checked against the merge request's changes_count.
	expect(t, (*reqs)[2], "GET", "/api/v4/projects/7/merge_requests/3", "")
}

// GitLab stops listing files past its limits: the count says how many there are.
func TestMergeRequestDiffsPartial(t *testing.T) {
	one := []map[string]any{{"old_path": "a.go", "new_path": "a.go", "diff": "@@ -1 +1 @@\n-a\n+b\n"}}
	for name, tc := range map[string]struct{ count any }{
		"more files than listed":  {"2"},
		"fewer files than listed": {"0"},
		"stopped counting":        {"1000+"},
		"not counted yet":         {""},
		"null":                    {nil},
		"a number, more":          {2},
		"a number, fewer":         {0},
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := diffsServer(t, one, tc.count)
			if _, err := c.MergeRequestDiffs(context.Background(), 7, 3); !errors.Is(err, ErrPartialDiff) {
				t.Fatalf("err = %v, want ErrPartialDiff", err)
			}
		})
	}
}

// An empty changes_count is GitLab not having counted yet: the error says so,
// not that the merge request changes 0 files.
func TestMergeRequestDiffsNotCountedYet(t *testing.T) {
	one := []map[string]any{{"old_path": "a.go", "new_path": "a.go", "diff": "@@ -1 +1 @@\n-a\n+b\n"}}
	c, _ := diffsServer(t, one, "")
	_, err := c.MergeRequestDiffs(context.Background(), 7, 3)
	if !errors.Is(err, ErrPartialDiff) {
		t.Fatalf("err = %v, want ErrPartialDiff", err)
	}
	if want := "the merge request's changes_count isn't available yet"; !strings.Contains(err.Error(), want) {
		t.Errorf("err = %q, want it to contain %q", err, want)
	}
	// An empty list needs no count.
	c, _ = diffsServer(t, nil, "")
	if got, err := c.MergeRequestDiffs(context.Background(), 7, 3); err != nil || len(got) != 0 {
		t.Errorf("empty list: got %v, err %v", got, err)
	}
}

// GitLab reports changes_count as a string, but a number or null must not
// break every GetMergeRequest caller.
func TestMergeRequestDiffsCountForms(t *testing.T) {
	one := []map[string]any{{"old_path": "a.go", "new_path": "a.go", "diff": "@@ -1 +1 @@\n-a\n+b\n"}}
	for name, count := range map[string]any{"string": "1", "number": 1} {
		t.Run(name, func(t *testing.T) {
			c, _ := diffsServer(t, one, count)
			got, err := c.MergeRequestDiffs(context.Background(), 7, 3)
			if err != nil || len(got) != 1 {
				t.Fatalf("got=%+v err=%v", got, err)
			}
		})
	}
	t.Run("null with no files", func(t *testing.T) {
		c, _ := diffsServer(t, nil, nil)
		if got, err := c.MergeRequestDiffs(context.Background(), 7, 3); err != nil || len(got) != 0 {
			t.Fatalf("got=%+v err=%v", got, err)
		}
	})
}

func TestGetMergeRequestChangesCount(t *testing.T) {
	for name, tc := range map[string]struct {
		json string
		want ChangesCount
	}{
		"string":       {`"12"`, "12"},
		"string plus":  {`"1000+"`, "1000+"},
		"empty string": {`""`, ""},
		"number":       {`12`, "12"},
		"zero":         {`0`, "0"},
		"null":         {`null`, ""},
		"absent":       {``, ""},
	} {
		t.Run(name, func(t *testing.T) {
			body := `{"iid":3`
			if tc.json != "" {
				body += `,"changes_count":` + tc.json
			}
			body += `}`
			c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, body)
			})
			mr, err := c.GetMergeRequest(context.Background(), 7, 3)
			if err != nil {
				t.Fatal(err)
			}
			if mr.ChangesCount != tc.want {
				t.Fatalf("ChangesCount = %q, want %q", mr.ChangesCount, tc.want)
			}
		})
	}
}

// A collapsed or too large file stays, with an empty patch.
func TestMergeRequestDiffsKeepsCollapsedFiles(t *testing.T) {
	c, _ := diffsServer(t, []map[string]any{
		{"old_path": "big.go", "new_path": "big.go", "diff": "", "collapsed": true},
		{"old_path": "huge.go", "new_path": "huge.go", "diff": "", "too_large": true},
	}, "2")
	got, err := c.MergeRequestDiffs(context.Background(), 7, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !got[0].Collapsed || got[0].Diff != "" || !got[1].TooLarge {
		t.Fatalf("diffs = %+v", got)
	}
}

// A merge request with no files: GitLab may not have counted yet.
func TestMergeRequestDiffsEmpty(t *testing.T) {
	for _, count := range []string{"", "0"} {
		c, _ := diffsServer(t, []map[string]any{}, count)
		got, err := c.MergeRequestDiffs(context.Background(), 7, 3)
		if err != nil || len(got) != 0 {
			t.Fatalf("count %q: got=%v err=%v", count, got, err)
		}
	}
}

func TestMergeRequestDiffsOverflow(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/diffs") {
			http.Error(w, `{"message":"404 Not Found"}`, 404)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"overflow": true, "changes": []map[string]any{{"old_path": "a.go", "new_path": "a.go"}}})
	})
	if _, err := c.MergeRequestDiffs(context.Background(), 7, 3); !errors.Is(err, ErrPartialDiff) {
		t.Fatalf("err = %v, want ErrPartialDiff", err)
	}
}

// A GitLab older than 15.7 has no /diffs: the deprecated /changes answers.
func TestMergeRequestDiffsFallsBackToChanges(t *testing.T) {
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/diffs") {
			http.Error(w, `{"message":"404 Not Found"}`, 404)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"changes": []map[string]any{
			{"old_path": "a.go", "new_path": "a.go", "diff": "@@ -1 +1 @@\n-a\n+b\n"},
		}})
	})
	got, err := c.MergeRequestDiffs(context.Background(), 7, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].NewPath != "a.go" || got[0].Diff != "@@ -1 +1 @@\n-a\n+b\n" {
		t.Fatalf("diffs = %+v", got)
	}
	if len(*reqs) != 2 {
		t.Fatalf("requests = %d", len(*reqs))
	}
	expect(t, (*reqs)[0], "GET", "/api/v4/projects/7/merge_requests/3/diffs", "per_page=100")
	expect(t, (*reqs)[1], "GET", "/api/v4/projects/7/merge_requests/3/changes", "")
}

// A merge request that is gone fails both: the error still matches ErrNotFound.
func TestMergeRequestDiffsNotFound(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "nope", 404) })
	if _, err := c.MergeRequestDiffs(context.Background(), 7, 3); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

// Only a 404 falls back; any other error is the answer.
func TestMergeRequestDiffsOtherErrorDoesNotFallBack(t *testing.T) {
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "no", 403) })
	if _, err := c.MergeRequestDiffs(context.Background(), 7, 3); !isStatus(err, 403) {
		t.Fatalf("err = %v", err)
	}
	if len(*reqs) != 1 {
		t.Fatalf("requests = %d", len(*reqs))
	}
}

func TestCompare(t *testing.T) {
	c, reqs := serve(t, jsonReply(map[string]any{"commits": []any{}, "diffs": []map[string]any{
		{"old_path": "a.go", "new_path": "a.go", "diff": "@@ -1 +1 @@\n-a\n+b\n"},
		{"old_path": "b.go", "new_path": "b.go", "deleted_file": true, "diff": ""},
	}}))
	got, err := c.Compare(context.Background(), 7, "aaa", "bbb")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].NewPath != "a.go" || !got[1].DeletedFile {
		t.Fatalf("diffs = %+v", got)
	}
	expect(t, (*reqs)[0], "GET", "/api/v4/projects/7/repository/compare", "from=aaa&straight=true&to=bbb")
}

func TestMergeBase(t *testing.T) {
	c, reqs := serve(t, jsonReply(map[string]any{"id": "ccc", "short_id": "ccc"}))
	got, err := c.MergeBase(context.Background(), 7, "aaa", "bbb")
	if err != nil || got != "ccc" {
		t.Fatalf("MergeBase = %q, %v; want ccc", got, err)
	}
	// refs[] is sent once per commit.
	expect(t, (*reqs)[0], "GET", "/api/v4/projects/7/repository/merge_base", "refs%5B%5D=aaa&refs%5B%5D=bbb")
}

func TestMergeBaseNotFound(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"404 Merge Base not found"}`))
	})
	if _, err := c.MergeBase(context.Background(), 7, "aaa", "bbb"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestComparePartial(t *testing.T) {
	for name, reply := range map[string]map[string]any{
		"timeout":   {"compare_timeout": true, "diffs": []map[string]any{{"old_path": "a.go", "new_path": "a.go"}}},
		"collapsed": {"diffs": []map[string]any{{"old_path": "a.go", "new_path": "a.go", "collapsed": true}}},
		"too large": {"diffs": []map[string]any{{"old_path": "a.go", "new_path": "a.go"}, {"old_path": "b.go", "new_path": "b.go", "too_large": true}}},
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := serve(t, jsonReply(reply))
			if _, err := c.Compare(context.Background(), 7, "aaa", "bbb"); !errors.Is(err, ErrPartialDiff) {
				t.Fatalf("err = %v, want ErrPartialDiff", err)
			}
		})
	}
}

// A reply with no diffs says nothing about what changed, so it is not taken
// for no change (ErrPartialDiff); an empty list is.
func TestCompareWithoutAListIsPartial(t *testing.T) {
	for name, reply := range map[string]map[string]any{
		"no diffs key": {"commits": []any{}},
		"null diffs":   {"commits": []any{}, "diffs": nil},
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := serve(t, jsonReply(reply))
			got, err := c.Compare(context.Background(), 7, "aaa", "bbb")
			if !errors.Is(err, ErrPartialDiff) || got != nil {
				t.Fatalf("got=%+v err=%v, want ErrPartialDiff", got, err)
			}
		})
	}
	c, _ := serve(t, jsonReply(map[string]any{"commits": []any{}, "diffs": []map[string]any{}}))
	if got, err := c.Compare(context.Background(), 7, "aaa", "bbb"); err != nil || len(got) != 0 {
		t.Fatalf("an empty list: got=%+v err=%v, want no diffs and no error", got, err)
	}
}

func TestDiscussions(t *testing.T) {
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("page") == "2" {
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": "d2", "notes": []map[string]any{
				{"id": 30, "body": "plain", "author": map[string]any{"id": 9}},
			}}})
			return
		}
		w.Header().Set("X-Next-Page", "2")
		_ = json.NewEncoder(w).Encode([]map[string]any{{"id": "d1", "individual_note": false, "notes": []map[string]any{
			{"id": 10, "body": "finding", "author": map[string]any{"id": 5}, "resolvable": true, "resolved": true,
				"position": map[string]any{"new_path": "a.go", "new_line": 12,
					"line_range": map[string]any{"start": map[string]any{"new_line": 12}, "end": map[string]any{"new_line": 14}}}},
			{"id": 11, "body": "reply", "author": map[string]any{"id": 9}},
		}}})
	})
	got, err := c.Discussions(context.Background(), 7, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "d1" || got[1].ID != "d2" || len(got[0].Notes) != 2 {
		t.Fatalf("discussions = %+v", got)
	}
	n := got[0].Notes[0]
	if n.ID != 10 || n.Body != "finding" || n.Author.ID != 5 || !n.Resolvable || !n.Resolved {
		t.Fatalf("note = %+v", n)
	}
	if n.Position == nil || n.Position.NewPath != "a.go" || n.Position.NewLine != 12 || n.Position.LineRange == nil || n.Position.LineRange.End.NewLine != 14 {
		t.Fatalf("position = %+v", n.Position)
	}
	if got[0].Notes[1].Position != nil || got[1].Notes[0].Position != nil {
		t.Fatalf("a note without a position has none: %+v", got)
	}
	expect(t, (*reqs)[0], "GET", "/api/v4/projects/7/merge_requests/3/discussions", "per_page=100")
	expect(t, (*reqs)[1], "GET", "/api/v4/projects/7/merge_requests/3/discussions", "page=2&per_page=100")
}

func TestCreateDiffDiscussion(t *testing.T) {
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"id":"abc123","notes":[{"id":77}]}`))
	})
	id, noteID, err := c.CreateDiffDiscussion(context.Background(), 7, 3, "hi", Position{
		BaseSHA: "b", StartSHA: "s", HeadSHA: "h", OldPath: "old.go", NewPath: "new.go", NewLine: 12,
	})
	if err != nil || id != "abc123" || noteID != 77 {
		t.Fatalf("id=%q note=%d err=%v", id, noteID, err)
	}
	expect(t, (*reqs)[0], "POST", "/api/v4/projects/7/merge_requests/3/discussions", "")
	var got map[string]any
	if err := json.Unmarshal([]byte((*reqs)[0].Body), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"body": "hi", "position": map[string]any{
		"position_type": "text", "base_sha": "b", "start_sha": "s", "head_sha": "h",
		"old_path": "old.go", "new_path": "new.go", "new_line": float64(12),
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("body = %s", (*reqs)[0].Body)
	}
}

func TestCreateDiffDiscussionUnchangedLine(t *testing.T) {
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"id":"abc123","notes":[{"id":77}]}`))
	})
	_, _, err := c.CreateDiffDiscussion(context.Background(), 7, 3, "hi", Position{
		BaseSHA: "b", StartSHA: "s", HeadSHA: "h", OldPath: "a.go", NewPath: "a.go", NewLine: 12, OldLine: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Position map[string]any `json:"position"`
	}
	if err := json.Unmarshal([]byte((*reqs)[0].Body), &got); err != nil {
		t.Fatal(err)
	}
	if got.Position["new_line"] != float64(12) || got.Position["old_line"] != float64(10) {
		t.Fatalf("position = %v", got.Position)
	}
}

func TestCreateDiffDiscussionRefused(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"400 Bad request - Note {:line_code=>[\"can't be blank\"]}"}`, 400)
	})
	_, _, err := c.CreateDiffDiscussion(context.Background(), 7, 3, "hi", Position{NewPath: "a.go", NewLine: 1})
	if !isStatus(err, 400) {
		t.Fatalf("err = %v", err)
	}
}

// A retried POST that GitLab had applied would start a second thread.
func TestCreateDiffDiscussionIsNotRetried(t *testing.T) {
	for _, status := range []int{502, 503, 429} {
		c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "busy", status) })
		_, _, err := c.CreateDiffDiscussion(context.Background(), 7, 3, "hi", Position{NewPath: "a.go", NewLine: 1})
		if !isStatus(err, status) {
			t.Fatalf("status %d: err = %v", status, err)
		}
		if len(*reqs) != 1 {
			t.Fatalf("status %d: requests = %d, want 1", status, len(*reqs))
		}
	}
}

func TestCreateDiffDiscussionConnectionErrorIsNotRetried(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		hj, _ := w.(http.Hijacker)
		conn, _, _ := hj.Hijack()
		conn.Close()
	}))
	defer srv.Close()
	c := New(srv.URL, testToken, srv.Client())
	c.sleep = func(ctx context.Context, d time.Duration) error { return nil }
	if _, _, err := c.CreateDiffDiscussion(context.Background(), 7, 3, "hi", Position{NewPath: "a.go", NewLine: 1}); err == nil {
		t.Fatal("want an error")
	}
	if n.Load() != 1 {
		t.Fatalf("requests = %d, want 1", n.Load())
	}
}

func TestCreateDiffDiscussionNoID(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"notes":[]}`))
	})
	if _, _, err := c.CreateDiffDiscussion(context.Background(), 7, 3, "hi", Position{NewPath: "a.go", NewLine: 1}); err == nil {
		t.Fatal("a reply without a discussion id must be an error")
	}
}

func TestReplyDiscussion(t *testing.T) {
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"id":88}`))
	})
	if err := c.ReplyDiscussion(context.Background(), 7, 3, "abc123", "thanks"); err != nil {
		t.Fatal(err)
	}
	expect(t, (*reqs)[0], "POST", "/api/v4/projects/7/merge_requests/3/discussions/abc123/notes", "")
	if (*reqs)[0].Body != `{"body":"thanks"}` {
		t.Fatalf("body = %s", (*reqs)[0].Body)
	}
}

func TestReplyDiscussionNotFound(t *testing.T) {
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "nope", 404) })
	if err := c.ReplyDiscussion(context.Background(), 7, 3, "abc123", "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveDiscussion(t *testing.T) {
	for _, resolved := range []bool{true, false} {
		c, reqs := serve(t, jsonReply(map[string]any{"id": "abc123"}))
		if err := c.ResolveDiscussion(context.Background(), 7, 3, "abc123", resolved); err != nil {
			t.Fatal(err)
		}
		want := "resolved=false"
		if resolved {
			want = "resolved=true"
		}
		expect(t, (*reqs)[0], "PUT", "/api/v4/projects/7/merge_requests/3/discussions/abc123", want)
		if (*reqs)[0].Body != "" {
			t.Fatalf("body = %s", (*reqs)[0].Body)
		}
	}
}

func TestGetProjectDiscussionsMustBeResolved(t *testing.T) {
	for name, tc := range map[string]struct {
		reply map[string]any
		want  *bool
	}{
		"true":    {map[string]any{"id": 7, "only_allow_merge_if_all_discussions_are_resolved": true}, ptrBool(true)},
		"false":   {map[string]any{"id": 7, "only_allow_merge_if_all_discussions_are_resolved": false}, ptrBool(false)},
		"missing": {map[string]any{"id": 7}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			c, reqs := serve(t, jsonReply(tc.reply))
			p, err := c.GetProject(context.Background(), "7")
			if err != nil {
				t.Fatal(err)
			}
			if (p.OnlyAllowMergeIfAllDiscussionsAreResolved == nil) != (tc.want == nil) ||
				(tc.want != nil && *p.OnlyAllowMergeIfAllDiscussionsAreResolved != *tc.want) {
				t.Fatalf("setting = %v", p.OnlyAllowMergeIfAllDiscussionsAreResolved)
			}
			expect(t, (*reqs)[0], "GET", "/api/v4/projects/7", "")
		})
	}
}

// underTerm is a context with a live term.
func underTerm() (context.Context, *lease.Term) {
	term := lease.NewTerm("a", 1, time.Now(), time.Hour)
	return lease.With(context.Background(), term), term
}

// wantNotLeader checks that err says the term ended, and nothing of the request.
func wantNotLeader(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, lease.ErrNotLeader) {
		t.Fatalf("err = %v; want ErrNotLeader", err)
	}
	var ue *url.Error
	if errors.As(err, &ue) || strings.Contains(err.Error(), testToken) || strings.Contains(err.Error(), "://") {
		t.Fatalf("the error shows the request: %v", err)
	}
}

func TestAnEndedTermSendsNothing(t *testing.T) {
	c, reqs := serve(t, jsonReply(map[string]any{"id": 5}))
	slept := 0
	c.sleep = func(context.Context, time.Duration) error { slept++; return nil }
	ctx, term := underTerm()
	term.End()
	for name, send := range map[string]func() error{
		"read":    func() error { _, err := c.CurrentUser(ctx); return err },
		"write":   func() error { _, err := c.CreateNote(ctx, 7, 3, "hi"); return err },
		"stream":  func() error { _, err := c.JobTrace(ctx, 7, 9); return err },
		"archive": func() error { _, err := c.Archive(ctx, 7, "abc"); return err },
		// Cleanup that outlives its caller keeps the term.
		"uncancelled": func() error { return c.DeleteHook(context.WithoutCancel(ctx), 7, 31) },
	} {
		t.Run(name, func(t *testing.T) { wantNotLeader(t, send()) })
	}
	if len(*reqs) != 0 || slept != 0 {
		t.Fatalf("requests = %d, retry waits = %d; want none", len(*reqs), slept)
	}
	// The same client still works for a caller with no term.
	if _, err := c.CurrentUser(context.Background()); err != nil || len(*reqs) != 1 {
		t.Fatalf("with no term: err = %v, requests = %d", err, len(*reqs))
	}
}

// The term ends in the wait before a retry: the retry is not sent.
func TestAnEndedTermIsNotRetried(t *testing.T) {
	ctx, term := underTerm()
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "down", 503) })
	slept := 0
	c.sleep = func(context.Context, time.Duration) error { slept++; term.End(); return nil }
	_, err := c.CurrentUser(ctx)
	wantNotLeader(t, err)
	if len(*reqs) != 1 || slept != 1 {
		t.Fatalf("requests = %d, retry waits = %d; want 1 of each", len(*reqs), slept)
	}
}

// The term can end during a wait of up to 30 s, and the wait must end with it.
func TestAnEndedTermStopsTheRetryWait(t *testing.T) {
	ctx, term := underTerm()
	time.AfterFunc(10*time.Millisecond, term.End)
	if err := sleepCtx(ctx, time.Hour); !errors.Is(err, lease.ErrNotLeader) {
		t.Fatalf("err = %v; want ErrNotLeader", err)
	}
}

// The term ends while the body of an answer is read.
func TestAnEndedTermStopsTheRead(t *testing.T) {
	for _, status := range []int{200, 500} {
		ctx, term := underTerm()
		release := make(chan struct{})
		c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"id":`)
			w.(http.Flusher).Flush()
			time.AfterFunc(20*time.Millisecond, term.End)
			select {
			case <-release:
			case <-r.Context().Done():
			}
		})
		t.Cleanup(func() { close(release) }) // before the server closes, which waits for the handler
		_, err := c.CurrentUser(ctx)
		wantNotLeader(t, err)
		if len(*reqs) != 1 {
			t.Fatalf("status %d: requests = %d, want 1", status, len(*reqs))
		}
	}
}

func TestAnEndedTermStopsTheReadOfAStreamError(t *testing.T) {
	ctx, term := underTerm()
	release := make(chan struct{})
	c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, "no")
		w.(http.Flusher).Flush()
		time.AfterFunc(20*time.Millisecond, term.End)
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	t.Cleanup(func() { close(release) })
	_, err := c.JobTrace(ctx, 7, 9)
	wantNotLeader(t, err)
}

func TestCreateDeployTokenRetries(t *testing.T) {
	n := 0
	var slept []time.Duration
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if n++; n == 1 {
			w.Header().Set("Retry-After", "7")
			http.Error(w, "slow down", 429)
			return
		}
		w.WriteHeader(201)
		_, _ = io.WriteString(w, `{"id":42,"token":"gldt-abc"}`)
	})
	c.sleep = func(_ context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	dt, err := c.CreateDeployToken(context.Background(), 7, "pergent", time.Now())
	if err != nil || dt.ID != 42 || dt.Token != "gldt-abc" {
		t.Fatalf("token = %+v, %v", dt, err)
	}
	if len(*reqs) != 2 || !reflect.DeepEqual(slept, []time.Duration{7 * time.Second}) {
		t.Fatalf("requests = %d, slept = %v; want 2 and one wait of 7s", len(*reqs), slept)
	}
}

// stops are the two ways a create is told to stop: the caller's context is
// cancelled (a shutdown), or the term ends. want is the error of a create that
// starts after it.
var stops = map[string]struct {
	start func() (ctx context.Context, stop func())
	want  error
}{
	"cancelled": {func() (context.Context, func()) {
		ctx, cancel := context.WithCancel(context.Background())
		return ctx, cancel
	}, context.Canceled},
	"term ended": {func() (context.Context, func()) {
		ctx, term := underTerm()
		return ctx, term.End
	}, lease.ErrNotLeader},
}

// A try under way finishes, so that the ID of the token GitLab made is known.
// No other try starts.
func TestCreateDeployTokenFinishesItsTry(t *testing.T) {
	for name, tc := range stops {
		t.Run(name, func(t *testing.T) {
			ctx, stop := tc.start()
			defer stop()
			c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) {
				stop()
				w.WriteHeader(201)
				_, _ = io.WriteString(w, `{"id":42,"token":"gldt-abc"}`)
			})
			dt, err := c.CreateDeployToken(ctx, 7, "pergent", time.Now())
			if err != nil || dt.ID != 42 || dt.Token != "gldt-abc" {
				t.Fatalf("token = %+v, %v; want the one GitLab made", dt, err)
			}
			if _, err := c.CreateDeployToken(ctx, 7, "pergent", time.Now()); !errors.Is(err, tc.want) {
				t.Errorf("a create after the stop = %v; want %v", err, tc.want)
			}
			if len(*reqs) != 1 {
				t.Errorf("requests = %d, want 1", len(*reqs))
			}
		})
	}
}

// A stop while GitLab answers 429, or in the wait after it, is the end: there is
// no second request.
func TestCreateDeployTokenStopsBetweenTries(t *testing.T) {
	for name, tc := range stops {
		for _, when := range []string{"in the answer", "in the wait"} {
			t.Run(name+" "+when, func(t *testing.T) {
				ctx, stop := tc.start()
				defer stop()
				c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) {
					if when == "in the answer" {
						stop()
					}
					http.Error(w, "slow down", 429)
				})
				waits := 0
				c.sleep = func(ctx context.Context, d time.Duration) error {
					waits++
					time.AfterFunc(10*time.Millisecond, stop)
					return sleepCtx(ctx, time.Hour) // the stop must end it
				}
				_, err := c.CreateDeployToken(ctx, 7, "pergent", time.Now())
				if err == nil {
					t.Fatal("no error")
				}
				if tc.want == lease.ErrNotLeader {
					wantNotLeader(t, err)
				}
				wantWaits := 0
				if when == "in the wait" {
					wantWaits = 1
				}
				if len(*reqs) != 1 || waits != wantWaits {
					t.Errorf("requests = %d, waits = %d; want 1 and %d", len(*reqs), waits, wantWaits)
				}
			})
		}
	}
}

// The wait is over at the moment of the stop: the next try is still not sent.
func TestCreateDeployTokenChecksBeforeEachTry(t *testing.T) {
	for name, tc := range stops {
		t.Run(name, func(t *testing.T) {
			ctx, stop := tc.start()
			defer stop()
			c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "slow down", 429) })
			c.sleep = func(context.Context, time.Duration) error { stop(); return nil }
			if _, err := c.CreateDeployToken(ctx, 7, "pergent", time.Now()); !errors.Is(err, tc.want) {
				t.Errorf("err = %v; want %v", err, tc.want)
			}
			if len(*reqs) != 1 {
				t.Errorf("requests = %d, want 1", len(*reqs))
			}
		})
	}
}

// endOnClose ends the term when the body of an answer is closed.
type endOnClose struct {
	base http.RoundTripper
	term *lease.Term
}

func (e endOnClose) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := e.base.RoundTrip(r)
	if err == nil {
		res.Body = closeBody{res.Body, e.term}
	}
	return res, err
}

type closeBody struct {
	io.ReadCloser
	term *lease.Term
}

func (b closeBody) Close() error {
	b.term.End()
	return b.ReadCloser.Close()
}

// The term ends right after a 503 was read: there is no wait for a retry that
// would be refused.
func TestAnEndedTermWaitsForNoRetry(t *testing.T) {
	ctx, term := underTerm()
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Error(w, "down", 503) })
	c.hc.Transport = endOnClose{c.hc.Transport, term}
	slept := 0
	c.sleep = func(context.Context, time.Duration) error { slept++; return nil }
	_, err := c.CurrentUser(ctx)
	wantNotLeader(t, err)
	if len(*reqs) != 1 || slept != 0 {
		t.Fatalf("requests = %d, retry waits = %d; want 1 and none", len(*reqs), slept)
	}
}

// lateEnd ends the term when a request fails, or the read of its body does, and
// not before the timeout of the http.Client has passed: the client closes
// Cancel right after it noted that.
type lateEnd struct {
	base http.RoundTripper
	end  func()
}

func (l lateEnd) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := l.base.RoundTrip(r)
	if err != nil {
		<-r.Cancel
		l.end()
		return nil, err
	}
	res.Body = lateEndBody{res.Body, r.Cancel, l.end}
	return res, nil
}

type lateEndBody struct {
	io.ReadCloser
	timedOut <-chan struct{}
	end      func()
}

func (b lateEndBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		<-b.timedOut
		b.end()
	}
	return n, err
}

// The client's timeout and the term are both over when a stream fails, as after
// a long freeze of the pod: the error must still name the term.
func TestAnEndedTermIsNamedAfterTheClientTimeout(t *testing.T) {
	for _, inBody := range []bool{false, true} {
		t.Run(map[bool]string{false: "headers", true: "body"}[inBody], func(t *testing.T) {
			release := make(chan struct{})
			c, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
				if inBody {
					_, _ = io.WriteString(w, "start")
					w.(http.Flusher).Flush()
				}
				select {
				case <-release:
				case <-r.Context().Done():
				}
			})
			t.Cleanup(func() { close(release) })
			base := c.hc.Transport
			// On a slow machine the timeout can pass before the headers come.
			// Then the body was never read, and a longer timeout is tried.
			for c.hc.Timeout = 100 * time.Millisecond; ; c.hc.Timeout *= 2 {
				ctx, term := underTerm()
				c.hc.Transport = lateEnd{base, term.End}
				rc, err := c.JobTrace(ctx, 7, 9)
				if inBody {
					if err != nil {
						if c.hc.Timeout > 30*time.Second {
							t.Fatalf("no headers: %v", err)
						}
						continue
					}
					_, err = io.ReadAll(rc)
					_ = rc.Close()
				}
				wantNotLeader(t, err)
				return
			}
		})
	}
}

func TestMergeRequestsUpdatedSince(t *testing.T) {
	since := time.Date(2026, 12, 17, 3, 0, 0, 0, time.FixedZone("x", 7*3600)) // 2026-12-16T20:00:00Z
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("page") == "2" {
			_, _ = w.Write([]byte(`[{"iid":3,"sha":"c3","updated_at":"2026-12-17T01:00:00Z"}]`))
			return
		}
		w.Header().Set("X-Next-Page", "2")
		_, _ = w.Write([]byte(`[{"iid":1,"sha":"c1","created_at":"2026-12-10T01:00:00Z","updated_at":"2026-12-16T21:00:00Z"},{"iid":2,"sha":"c2","updated_at":"2026-12-16T22:00:00Z"}]`))
	})
	mrs, complete, err := c.MergeRequestsUpdatedSince(context.Background(), 7, since, 5)
	if err != nil || !complete || len(mrs) != 3 || mrs[2].IID != 3 {
		t.Fatalf("mrs=%+v complete=%v err=%v", mrs, complete, err)
	}
	if !mrs[0].UpdatedAt.Equal(time.Date(2026, 12, 16, 21, 0, 0, 0, time.UTC)) || mrs[0].CreatedAt.IsZero() {
		t.Fatalf("times = %v %v", mrs[0].CreatedAt, mrs[0].UpdatedAt)
	}
	if len(*reqs) != 2 {
		t.Fatalf("requests = %d", len(*reqs))
	}
	q, err := url.ParseQuery((*reqs)[0].Query)
	if err != nil {
		t.Fatal(err)
	}
	want := url.Values{"state": {"opened"}, "updated_after": {"2026-12-16T20:00:00Z"}, "order_by": {"updated_at"}, "sort": {"asc"}, "per_page": {"100"}}
	if !reflect.DeepEqual(q, want) {
		t.Fatalf("query = %v, want %v", q, want)
	}
	expect(t, (*reqs)[0], "GET", "/api/v4/projects/7/merge_requests", (*reqs)[0].Query)

	// maxPages 1 with a next page: not complete.
	c, reqs = serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Next-Page", "2")
		_, _ = w.Write([]byte(`[{"iid":1}]`))
	})
	mrs, complete, err = c.MergeRequestsUpdatedSince(context.Background(), 7, since, 1)
	if err != nil || complete || len(mrs) != 1 || len(*reqs) != 1 {
		t.Fatalf("mrs=%+v complete=%v err=%v requests=%d", mrs, complete, err, len(*reqs))
	}
}

func TestEnsureHookReportsAlertStatus(t *testing.T) {
	c, reqs := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "GET" {
			_, _ = w.Write([]byte(`[{"id":9,"url":"https://pergent.example.com/webhook","alert_status":"temporarily_disabled","disabled_until":"2026-12-17T10:00:00Z"}]`))
			return
		}
		_, _ = w.Write([]byte(`{"id":9}`))
	})
	h, err := c.EnsureHook(context.Background(), 7, "https://pergent.example.com/webhook", "s3cret")
	if err != nil || h.ID != 9 || h.AlertStatus != "temporarily_disabled" {
		t.Fatalf("hook=%+v err=%v", h, err)
	}
	if h.DisabledUntil == nil || !h.DisabledUntil.Equal(time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("disabled_until = %v", h.DisabledUntil)
	}
	if len(*reqs) != 2 || (*reqs)[1].Method != "PUT" {
		t.Fatalf("requests = %+v", *reqs)
	}
}
