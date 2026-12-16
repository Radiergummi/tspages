package tsservice

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// fakeAPI is an httptest server answering the OAuth token endpoint and the
// API paths. Tokens encode the requested scope, so handlers can tell which
// token source made a call.
type fakeAPI struct {
	*httptest.Server

	mu           sync.Mutex
	tokenScopes  []string
	tokenSecrets []string
	callScopes   map[string]string // "METHOD path" -> scope of the bearer token
	handler      func(w http.ResponseWriter, r *http.Request)
}

func newFakeAPI(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) *fakeAPI {
	t.Helper()
	f := &fakeAPI{callScopes: map[string]string{}, handler: handler}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/oauth/token" {
			if err := r.ParseForm(); err != nil {
				t.Errorf("parsing token request: %v", err)
			}
			secret := r.PostForm.Get("client_secret")
			if _, pw, ok := r.BasicAuth(); ok {
				secret = pw
			}
			f.mu.Lock()
			f.tokenScopes = append(f.tokenScopes, r.PostForm.Get("scope"))
			f.tokenSecrets = append(f.tokenSecrets, secret)
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{
				"access_token": "tok-" + r.PostForm.Get("scope"),
				"token_type":   "Bearer",
				"expires_in":   3600,
			})
			return
		}
		f.mu.Lock()
		f.callScopes[r.Method+" "+r.URL.Path] = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer tok-")
		f.mu.Unlock()
		f.handler(w, r)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeAPI) secret(base string) string {
	return base + "?ephemeral=false&preauthorized=true&baseURL=" + url.QueryEscape(f.URL)
}

func (f *fakeAPI) api(t *testing.T, tags ...string) (Definitions, Devices) {
	t.Helper()
	defs, devs := NewAPI(f.secret("tskey-client-abc"), tags)
	if defs == nil || devs == nil {
		t.Fatal("NewAPI returned nil for an OAuth secret")
	}
	return defs, devs
}

func reply(code int) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		w.Write([]byte(`{"message":"nope"}`))
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func TestNewAPI_PlainKey(t *testing.T) {
	defs, devs := NewAPI("tskey-auth-x", []string{"tag:pages"})
	if defs != nil || devs != nil {
		t.Errorf("NewAPI(plain key) = %v, %v; want nil, nil", defs, devs)
	}
}

func TestNewAPI_StripsTsnetQuery(t *testing.T) {
	f := newFakeAPI(t, func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, map[string]any{}) })
	defs, _ := f.api(t, "tag:pages")
	if err := defs.Delete(context.Background(), "docs"); err != nil {
		t.Fatal(err)
	}
	if len(f.tokenSecrets) != 1 || f.tokenSecrets[0] != "tskey-client-abc" {
		t.Errorf("client_secret = %v, want [tskey-client-abc]", f.tokenSecrets)
	}
}

func TestNewAPI_SeparateScopes(t *testing.T) {
	f := newFakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/devices") && !strings.Contains(r.URL.Path, "vip-services") {
			writeJSON(w, map[string]any{"devices": []any{}})
			return
		}
		writeJSON(w, map[string]any{"vipServices": []any{}, "hosts": []any{}})
	})
	defs, devs := f.api(t, "tag:pages")
	ctx := context.Background()

	if err := defs.Ensure(ctx, "docs"); err != nil {
		t.Fatal(err)
	}
	if _, err := defs.ListManaged(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := defs.Approval(ctx, "docs", "n1"); err != nil {
		t.Fatal(err)
	}
	if err := defs.Delete(ctx, "docs"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := devs.Find(ctx, "docs.t.ts.net", []string{"tag:pages"}); err != nil {
		t.Fatal(err)
	}
	if err := devs.Delete(ctx, "n1"); err != nil {
		t.Fatal(err)
	}

	for call, want := range map[string]string{
		"PUT /api/v2/tailnet/-/vip-services/svc:docs":         "services",
		"GET /api/v2/tailnet/-/vip-services":                  "services",
		"GET /api/v2/tailnet/-/vip-services/svc:docs/devices": "services",
		"DELETE /api/v2/tailnet/-/vip-services/svc:docs":      "services",
		"GET /api/v2/tailnet/-/devices":                       "devices:core",
		"DELETE /api/v2/device/n1":                            "devices:core",
	} {
		if got := f.callScopes[call]; got != want {
			t.Errorf("%s used scope %q, want %q", call, got, want)
		}
	}
	for _, s := range f.tokenScopes {
		if s != "services" && s != "devices:core" {
			t.Errorf("token requested scope %q, want services or devices:core only", s)
		}
	}
}

func TestEnsure_PutsDefinition(t *testing.T) {
	var body map[string]any
	f := newFakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/api/v2/tailnet/-/vip-services/svc:docs" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		json.NewDecoder(r.Body).Decode(&body)
		writeJSON(w, map[string]any{})
	})
	defs, _ := f.api(t, "tag:pages")
	if err := defs.Ensure(context.Background(), "docs"); err != nil {
		t.Fatal(err)
	}
	if got := body["ports"]; !reflect.DeepEqual(got, []any{"tcp:443", "tcp:80"}) {
		t.Errorf("ports = %v", got)
	}
	if got := body["tags"]; !reflect.DeepEqual(got, []any{"tag:pages"}) {
		t.Errorf("tags = %v", got)
	}
	if got := body["comment"]; got != ManagedComment {
		t.Errorf("comment = %v, want %q", got, ManagedComment)
	}
}

func TestEnsure_Conflict(t *testing.T) {
	f := newFakeAPI(t, reply(http.StatusConflict))
	defs, _ := f.api(t, "tag:pages")
	if err := defs.Ensure(context.Background(), "docs"); !errors.Is(err, ErrNameTaken) {
		t.Errorf("err = %v, want ErrNameTaken", err)
	}
}

func TestEnsure_404MeansMissingScope(t *testing.T) {
	f := newFakeAPI(t, reply(http.StatusNotFound))
	defs, _ := f.api(t, "tag:pages")
	if err := defs.Ensure(context.Background(), "docs"); !errors.Is(err, ErrMissingScope) {
		t.Errorf("err = %v, want ErrMissingScope", err)
	}
}

func TestDelete_NotFoundIsNil(t *testing.T) {
	f := newFakeAPI(t, reply(http.StatusNotFound))
	_, devs := f.api(t, "tag:pages")
	if err := devs.Delete(context.Background(), "n1"); err != nil {
		t.Errorf("Devices.Delete = %v, want nil", err)
	}
}

func TestDevices_403MeansMissingScope(t *testing.T) {
	f := newFakeAPI(t, reply(http.StatusForbidden))
	_, devs := f.api(t, "tag:pages")
	if err := devs.Delete(context.Background(), "n1"); !errors.Is(err, ErrMissingScope) {
		t.Errorf("Delete err = %v, want ErrMissingScope", err)
	}
	if _, _, err := devs.Find(context.Background(), "docs.t.ts.net", []string{"tag:pages"}); !errors.Is(err, ErrMissingScope) {
		t.Errorf("Find err = %v, want ErrMissingScope", err)
	}
}

func TestListManaged_FiltersByComment(t *testing.T) {
	f := newFakeAPI(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"vipServices": []map[string]any{
			{"name": "svc:docs", "comment": ManagedComment},
			{"name": "svc:other", "comment": ""},
		}})
	})
	defs, _ := f.api(t, "tag:pages")
	got, err := defs.ListManaged(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"docs"}) {
		t.Errorf("ListManaged = %v, want [docs]", got)
	}
}

func TestApproval(t *testing.T) {
	tests := []struct {
		name  string
		hosts []map[string]any
		want  Approval
	}{
		{"approved", []map[string]any{{"nodeId": "n1", "approvalLevel": "approved:manual"}}, "approved"},
		{"not approved", []map[string]any{{"nodeId": "n1", "approvalLevel": "not-approved"}}, "pending"},
		{"host missing", []map[string]any{{"nodeId": "n2", "approvalLevel": "approved:manual"}}, "pending"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v2/tailnet/-/vip-services/svc:docs/devices" {
					t.Errorf("unexpected path %s", r.URL.Path)
				}
				writeJSON(w, map[string]any{"hosts": tt.hosts})
			})
			defs, _ := f.api(t, "tag:pages")
			got, err := defs.Approval(context.Background(), "docs", "n1")
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("Approval = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestFind_RequiresNameAndTags(t *testing.T) {
	f := newFakeAPI(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"devices": []map[string]any{
			{"id": "1", "nodeId": "nA", "name": "docs.t.ts.net.", "tags": []string{"tag:pages"}},
			{"id": "2", "nodeId": "nB", "name": "docs.t.ts.net", "tags": []string{"tag:other"}},
			{"id": "3", "nodeId": "nC", "name": "blog.t.ts.net", "tags": []string{"tag:pages"}},
		}})
	})
	_, devs := f.api(t, "tag:pages")

	id, found, err := devs.Find(context.Background(), "docs.t.ts.net", []string{"tag:pages"})
	if err != nil || !found || id != "nA" {
		t.Errorf("Find = %q, %v, %v; want nA, true, nil", id, found, err)
	}
	_, found, err = devs.Find(context.Background(), "docs.t.ts.net", []string{"tag:x"})
	if err != nil || found {
		t.Errorf("Find with other tags = found %v, err %v; want not found", found, err)
	}
}

func TestDelete_NotFoundConfirmedByList(t *testing.T) {
	list := func(code int) func(http.ResponseWriter, *http.Request) {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && r.URL.Path == "/api/v2/tailnet/-/vip-services" && code == http.StatusOK {
				writeJSON(w, map[string]any{"vipServices": []any{}})
				return
			}
			reply(code)(w, r)
		}
	}
	t.Run("list ok means gone", func(t *testing.T) {
		f := newFakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodDelete {
				reply(http.StatusNotFound)(w, r)
				return
			}
			list(http.StatusOK)(w, r)
		})
		defs, _ := f.api(t, "tag:pages")
		if err := defs.Delete(context.Background(), "docs"); err != nil {
			t.Errorf("err = %v, want nil", err)
		}
	})
	t.Run("list 404 means missing scope", func(t *testing.T) {
		f := newFakeAPI(t, reply(http.StatusNotFound))
		defs, _ := f.api(t, "tag:pages")
		if err := defs.Delete(context.Background(), "docs"); !errors.Is(err, ErrMissingScope) {
			t.Errorf("err = %v, want ErrMissingScope", err)
		}
	})
}

func TestListManaged_404MeansMissingScope(t *testing.T) {
	f := newFakeAPI(t, reply(http.StatusNotFound))
	defs, _ := f.api(t, "tag:pages")
	if _, err := defs.ListManaged(context.Background()); !errors.Is(err, ErrMissingScope) {
		t.Errorf("err = %v, want ErrMissingScope", err)
	}
}

func TestApproval_Errors(t *testing.T) {
	tests := []struct {
		name         string
		code         int
		wantScopeErr bool
	}{
		{"404 means missing scope", http.StatusNotFound, true},
		{"500 is an error", http.StatusInternalServerError, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeAPI(t, reply(tt.code))
			defs, _ := f.api(t, "tag:pages")
			got, err := defs.Approval(context.Background(), "docs", "n1")
			if err == nil {
				t.Fatal("err = nil, want error")
			}
			if errors.Is(err, ErrMissingScope) != tt.wantScopeErr {
				t.Errorf("errors.Is(ErrMissingScope) = %v, want %v (err %v)", !tt.wantScopeErr, tt.wantScopeErr, err)
			}
			if got != Unknown {
				t.Errorf("Approval = %q, want %q", got, Unknown)
			}
		})
	}
}
