package tsservice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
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
	defs, devs := NewAPI(f.secret("tskey-client-abc"), tags, "Pages", "nSelf")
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
	defs, devs := NewAPI("tskey-auth-x", []string{"tag:pages"}, "pages", "nSelf")
	if defs != nil || devs != nil {
		t.Errorf("NewAPI(plain key) = %v, %v; want nil, nil", defs, devs)
	}
}

func TestNewAPI_StripsTsnetQuery(t *testing.T) {
	f := newFakeAPI(t, func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, map[string]any{}) })
	defs, _ := f.api(t, "tag:pages")
	if _, err := defs.ListManaged(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.tokenSecrets) != 1 || f.tokenSecrets[0] != "tskey-client-abc" {
		t.Errorf("client_secret = %v, want [tskey-client-abc]", f.tokenSecrets)
	}
}

func TestNewAPI_SeparateScopes(t *testing.T) {
	f := newFakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete && r.URL.Path == "/api/v2/device/n1" {
			reply(http.StatusNotFound)(w, r)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/devices") && !strings.Contains(r.URL.Path, "vip-services") {
			writeJSON(w, map[string]any{"devices": []any{}})
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/api/v2/tailnet/-/vip-services/svc:docs" {
			writeJSON(w, map[string]any{"name": "svc:docs", "comment": ManagedComment("pages", "nSelf")})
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
	if want := []string{"services", "devices:core"}; !reflect.DeepEqual(f.tokenScopes, want) {
		t.Errorf("token requests = %v, want one per scope %v", f.tokenScopes, want)
	}
}

func TestEnsure_TokenFetchTimesOut(t *testing.T) {
	prev := tokenTimeout
	tokenTimeout = 100 * time.Millisecond
	t.Cleanup(func() { tokenTimeout = prev })
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		select {
		case <-release:
		case <-time.After(5 * time.Second):
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	defs, _ := NewAPI("tskey-client-abc?baseURL="+url.QueryEscape(srv.URL), []string{"tag:pages"}, "pages", "nSelf")

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	start := time.Now()
	err := defs.Ensure(ctx, "docs")

	if err == nil {
		t.Error("Ensure = nil, want a token error")
	}
	if d := time.Since(start); d >= time.Second {
		t.Errorf("Ensure took %v, want the token timeout to end it", d)
	}
}

func TestEnsure_PutsDefinition(t *testing.T) {
	var body map[string]any
	f := newFakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/tailnet/-/vip-services/svc:docs" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if r.Method == http.MethodGet {
			reply(http.StatusNotFound)(w, r)
			return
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
	if got := body["comment"]; got != "managed-by: tspages (pages, nSelf)" {
		t.Errorf("comment = %v, want %q", got, "managed-by: tspages (pages, nSelf)")
	}
}

// existing answers GET svc:docs with a service carrying comment, and records
// whether anything was written.
func existing(comment string, wrote *bool) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			writeJSON(w, map[string]any{"name": "svc:docs", "comment": comment})
		default:
			*wrote = true
			writeJSON(w, map[string]any{})
		}
	}
}

func TestEnsure_UpdatesOwnService(t *testing.T) {
	var wrote bool
	f := newFakeAPI(t, existing(ManagedComment("pages", "nSelf"), &wrote))
	defs, _ := f.api(t, "tag:pages")
	if err := defs.Ensure(context.Background(), "docs"); err != nil {
		t.Fatal(err)
	}
	if !wrote {
		t.Error("own service not updated")
	}
}

func TestEnsure_RefusesForeignService(t *testing.T) {
	for _, comment := range []string{"", "managed-by: tspages", "managed-by: tspages (pages)", ManagedComment("staging", "nSelf"), ManagedComment("pages", "nOther")} {
		t.Run(comment, func(t *testing.T) {
			var wrote bool
			f := newFakeAPI(t, existing(comment, &wrote))
			defs, _ := f.api(t, "tag:pages")
			if err := defs.Ensure(context.Background(), "docs"); !errors.Is(err, ErrForeign) {
				t.Errorf("err = %v, want ErrForeign", err)
			}
			if wrote {
				t.Error("foreign service was overwritten")
			}
		})
	}
}

func TestDelete_RefusesForeignService(t *testing.T) {
	var wrote bool
	f := newFakeAPI(t, existing("hand-made", &wrote))
	defs, _ := f.api(t, "tag:pages")
	if err := defs.Delete(context.Background(), "docs"); !errors.Is(err, ErrForeign) {
		t.Errorf("err = %v, want ErrForeign", err)
	}
	if wrote {
		t.Error("foreign service was deleted")
	}
}

func TestDelete_DeletesOwnService(t *testing.T) {
	var wrote bool
	f := newFakeAPI(t, existing(ManagedComment("pages", "nSelf"), &wrote))
	defs, _ := f.api(t, "tag:pages")
	if err := defs.Delete(context.Background(), "docs"); err != nil {
		t.Fatal(err)
	}
	if !wrote {
		t.Error("own service not deleted")
	}
}

func TestEnsure_Conflict(t *testing.T) {
	f := newFakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			reply(http.StatusNotFound)(w, r)
			return
		}
		reply(http.StatusConflict)(w, r)
	})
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

func TestDevicesDelete_NotFoundConfirmedByList(t *testing.T) {
	tests := []struct {
		name      string
		listCode  int
		wantErr   bool
		wantScope bool
	}{
		{"list ok means gone", http.StatusOK, false, false},
		{"list 404 means missing scope", http.StatusNotFound, true, true},
		{"list 403 means missing scope", http.StatusForbidden, true, true},
		{"list 500 is an error", http.StatusInternalServerError, true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodDelete:
					reply(http.StatusNotFound)(w, r)
				case tt.listCode == http.StatusOK:
					writeJSON(w, map[string]any{"devices": []any{}})
				default:
					reply(tt.listCode)(w, r)
				}
			})
			_, devs := f.api(t, "tag:pages")
			err := devs.Delete(context.Background(), "n1")
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, want error %v", err, tt.wantErr)
			}
			if errors.Is(err, ErrMissingScope) != tt.wantScope {
				t.Errorf("errors.Is(ErrMissingScope) = %v, want %v (err %v)", !tt.wantScope, tt.wantScope, err)
			}
			if f.callScopes["GET /api/v2/tailnet/-/devices"] == "" {
				t.Error("404 not confirmed with a devices list call")
			}
		})
	}
}

func TestDevices_403MeansMissingScope(t *testing.T) {
	f := newFakeAPI(t, reply(http.StatusForbidden))
	_, devs := f.api(t, "tag:pages")
	if err := devs.Delete(context.Background(), "n1"); !errors.Is(err, ErrMissingScope) {
		t.Errorf("Delete err = %v, want ErrMissingScope", err)
	}
}

func TestListManaged_FiltersByComment(t *testing.T) {
	f := newFakeAPI(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"vipServices": []map[string]any{
			{"name": "svc:docs", "comment": ManagedComment("pages", "nSelf")},
			{"name": "svc:other", "comment": ""},
			{"name": "svc:prod", "comment": ManagedComment("prod", "nProd")},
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
			if r.URL.Path == "/api/v2/tailnet/-/vip-services/svc:docs" {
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

func TestEnsure_UnchangedServiceIsNotRewritten(t *testing.T) {
	var wrote bool
	f := newFakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			wrote = true
		}
		writeJSON(w, map[string]any{
			"name":    "svc:docs",
			"comment": ManagedComment("pages", "nSelf"),
			"addrs":   []string{"100.100.0.1"},
			"ports":   []string{"tcp:80", "tcp:443"},
			"tags":    []string{"tag:pages"},
		})
	})
	defs, _ := f.api(t, "tag:pages")
	if err := defs.Ensure(context.Background(), "docs"); err != nil {
		t.Fatal(err)
	}
	if wrote {
		t.Error("service rewritten although its ports and tags already match")
	}
}

func TestEnsure_UpdateKeepsAddrs(t *testing.T) {
	var put map[string]any
	f := newFakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			if err := json.NewDecoder(r.Body).Decode(&put); err != nil {
				t.Errorf("decoding PUT body: %v", err)
			}
			writeJSON(w, map[string]any{})
			return
		}
		writeJSON(w, map[string]any{
			"name":    "svc:docs",
			"comment": ManagedComment("pages", "nSelf"),
			"addrs":   []string{"100.100.0.1", "fd7a::1"},
			"ports":   []string{"tcp:443"},
			"tags":    []string{"tag:old"},
		})
	})
	defs, _ := f.api(t, "tag:pages")
	if err := defs.Ensure(context.Background(), "docs"); err != nil {
		t.Fatal(err)
	}
	if put == nil {
		t.Fatal("service with other ports and tags not updated")
	}
	if got := fmt.Sprint(put["addrs"]); got != "[100.100.0.1 fd7a::1]" {
		t.Errorf("PUT addrs = %s, want the service's existing addresses", got)
	}
}

func TestApproval_404WithServiceGone(t *testing.T) {
	f := newFakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/tailnet/-/vip-services" {
			writeJSON(w, map[string]any{"vipServices": []any{map[string]any{"name": "svc:blog"}}})
			return
		}
		reply(http.StatusNotFound)(w, r)
	})
	defs, _ := f.api(t, "tag:pages")
	got, err := defs.Approval(context.Background(), "docs", "n1")
	if !errors.Is(err, ErrNotDefined) || errors.Is(err, ErrMissingScope) {
		t.Errorf("err = %v, want ErrNotDefined", err)
	}
	if got != Unknown {
		t.Errorf("Approval = %q, want %q", got, Unknown)
	}
}

func TestManagedComment_TellsInstancesWithOneHostnameApart(t *testing.T) {
	if ManagedComment("pages", "nA") == ManagedComment("pages", "nB") {
		t.Error("two control planes with the same hostname share a comment")
	}
}

// Seen on a real tailnet: while a device holds the name, reading svc:<name>
// answers 400 "name exists but is not a service", and creating it answers 409.
func TestEnsure_NameHeldByDevice(t *testing.T) {
	f := newFakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte(`{"message":"name exists but is not a service"}`))
			return
		}
		w.WriteHeader(http.StatusConflict)
		w.Write([]byte(`{"message":"conflict"}`))
	})
	defs, _ := f.api(t, "tag:pages")
	if err := defs.Ensure(context.Background(), "docs"); !errors.Is(err, ErrNameTaken) {
		t.Errorf("err = %v, want ErrNameTaken", err)
	}
}
