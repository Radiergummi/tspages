package multihost

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"tspages/internal/tsservice"
)

// gatedDefs holds every Ensure call until release is closed, and closes
// entered when the first one arrives.
type gatedDefs struct {
	*fakeDefs
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func (f *servicesFixture) gateEnsure() *gatedDefs {
	g := &gatedDefs{fakeDefs: f.defs, entered: make(chan struct{}), release: make(chan struct{})}
	f.m.definitions = g
	return g
}

func (d *gatedDefs) Ensure(ctx context.Context, site string) error {
	d.once.Do(func() { close(d.entered) })
	<-d.release
	return d.fakeDefs.Ensure(ctx, site)
}

func lastIndex(evs []string, s string) int {
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i] == s {
			return i
		}
	}
	return -1
}

func foreignErr() error { return fmt.Errorf("svc:docs: %w", tsservice.ErrForeign) }

func TestServiceSite_ForeignServiceIsNotAdvertised(t *testing.T) {
	f := newServicesFixture(t, true, false)
	f.defs.ensureErr = foreignErr()
	f.defs.deleteErr = foreignErr()

	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatalf("EnsureServer: %v", err)
	}

	if calls := f.host.callList(); len(calls) != 0 {
		t.Errorf("ListenService calls = %v, want none for a service someone else defined", calls)
	}
	if h := f.m.Hosting("docs"); h.Status != "error" || !strings.Contains(h.Error, "not created by this tspages instance") {
		t.Errorf("Hosting = %+v, want an error naming the foreign service", h)
	}
	if exists(f.m.markerPath("docs")) {
		t.Error("marker written for a service this instance didn't create")
	}
}

func TestServiceSite_OwnServiceTurnedForeignStopsListening(t *testing.T) {
	f := newServicesFixture(t, true, false)
	markFile(t, f, "docs")
	f.defs.ensureErr = foreignErr()
	f.defs.deleteErr = foreignErr()

	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatalf("EnsureServer: %v", err)
	}

	if len(f.host.callList()) == 0 {
		t.Fatal("site with a marker did not listen before asking the API")
	}
	f.allListenersClosed(t)
	if h := f.m.Hosting("docs"); h.Status != "error" {
		t.Errorf("Hosting = %+v, want an error", h)
	}
}

func TestServiceSite_ForeignServiceGoneStartsListening(t *testing.T) {
	f := newServicesFixture(t, true, false)
	f.defs.ensureErr = foreignErr()
	f.defs.deleteErr = foreignErr()
	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatal(err)
	}

	f.defs.ensureErr, f.defs.deleteErr = nil, nil
	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatalf("EnsureServer: %v", err)
	}

	if n := len(f.host.callList()); n != 2 {
		t.Errorf("ListenService called %d times, want 2", n)
	}
	if h := f.m.Hosting("docs"); h.Error != "" {
		t.Errorf("Hosting = %+v, want no error once the name is free", h)
	}
	if n := f.m.RunningCount(); n != 1 {
		t.Errorf("running = %d, want 1", n)
	}
}

func TestServiceSite_ControlPlaneNameIsNotAdvertised(t *testing.T) {
	f := newServicesFixture(t, true, false)
	f.m.controlHostname = "docs"

	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatalf("EnsureServer: %v", err)
	}

	if calls := f.host.callList(); len(calls) != 0 {
		t.Errorf("ListenService calls = %v, want none", calls)
	}
}

func TestStart_DefinitionErrorKeepsOldDevice(t *testing.T) {
	for _, defErr := range []error{
		fmt.Errorf("creating svc:docs: %w", tsservice.ErrMissingScope),
		errors.New("service limit reached"),
		foreignErr(),
	} {
		t.Run(defErr.Error(), func(t *testing.T) {
			f := newServicesFixture(t, true, false)
			f.defs.ensureErr = defErr
			f.defs.deleteErr = defErr
			writeState(t, f.m.stateDir, "docs", "n9")

			if err := f.m.EnsureServer("docs"); err != nil {
				t.Fatalf("EnsureServer: %v", err)
			}

			if n := f.devs.callCount(); n != 0 {
				t.Errorf("devices API called %d times, want 0 (events %v)", n, f.ev.all())
			}
			if !exists(filepath.Join(f.m.stateDir, "sites", "docs")) {
				t.Error("old node's state removed although the service can't be defined")
			}
		})
	}
}

func TestStart_NameTakenDeletesOldDeviceAndDefinesAgain(t *testing.T) {
	f := newServicesFixture(t, true, false)
	f.defs.ensureErrs = []error{fmt.Errorf("creating svc:docs: %w", tsservice.ErrNameTaken)}
	writeState(t, f.m.stateDir, "docs", "n9")

	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatalf("EnsureServer: %v", err)
	}

	evs := f.ev.all()
	if !before(evs, "listen docs:443", "delete device n9") || lastIndex(evs, "ensure docs") < lastIndex(evs, "delete device n9") {
		t.Errorf("events = %v, want listen, delete device n9, then ensure", evs)
	}
	if h := f.m.Hosting("docs"); h.Error != "" {
		t.Errorf("Hosting = %+v, want no error after the device made way", h)
	}
}

func corruptSiteConfig(t *testing.T, f *servicesFixture, site string) {
	t.Helper()
	path := filepath.Join(f.dataDir, "sites", site, "config.toml")
	if err := os.WriteFile(path, []byte("public = = nope"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestEnsureServer_ConfigReadErrorKeepsPublicNode(t *testing.T) {
	f := newServicesFixture(t, true, true)
	f.useNodeFake()
	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatal(err)
	}
	writeState(t, f.m.stateDir, "docs", "n9")
	if err := os.Remove(filepath.Join(f.dataDir, "sites", "docs", "deployments", "d1", "config.toml")); err != nil {
		t.Fatal(err)
	}
	corruptSiteConfig(t, f, "docs")

	if err := f.m.EnsureServer("docs"); err == nil {
		t.Error("EnsureServer succeeded with an unreadable config")
	}

	evs := f.ev.all()
	if countOf(evs, "close node docs") != 0 || countOf(evs, "delete device n9") != 0 {
		t.Errorf("events = %v, want the public node and its device kept", evs)
	}
	if ss := f.server(t, "docs"); ss.isService || !ss.isPublic {
		t.Errorf("site no longer a public node: %+v", ss)
	}
}

func TestEnsureServer_ConfigReadErrorStartsNothing(t *testing.T) {
	f := newServicesFixture(t, true, false)
	corruptSiteConfig(t, f, "docs")

	if err := f.m.EnsureServer("docs"); err == nil {
		t.Error("EnsureServer succeeded with an unreadable config")
	}

	if evs := f.ev.all(); len(evs) != 0 {
		t.Errorf("events = %v, want none", evs)
	}
	if f.m.IsRunning("docs") {
		t.Error("site started although its config can't be read")
	}
}

func TestServicesMode_StopDuringStartRetiresSite(t *testing.T) {
	f := newServicesFixture(t, true, false)
	g := f.gateEnsure()
	done := make(chan error)
	go func() { done <- f.m.EnsureServer("docs") }()
	<-g.entered
	if err := f.m.StopServer("docs"); err != nil {
		t.Fatal(err)
	}
	close(g.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	if f.m.IsRunning("docs") {
		t.Error("site running although it was stopped while starting")
	}
	f.allListenersClosed(t)
	evs := f.ev.all()
	if lastIndex(evs, "delete docs") < lastIndex(evs, "ensure docs") {
		t.Errorf("events = %v, want the definition deleted after the start defined it", evs)
	}
	if exists(f.m.markerPath("docs")) {
		t.Error("marker remains")
	}
}

func TestStartExisting_ServicesMode_DeletesDefinitionsWithoutSite(t *testing.T) {
	f := newServicesFixture(t, true, false)
	markFile(t, f, "gone")
	markFile(t, f, "docs")

	if err := f.m.StartExistingSites(); err != nil {
		t.Fatal(err)
	}

	evs := f.ev.all()
	if countOf(evs, "delete gone") != 1 || countOf(evs, "delete docs") != 0 {
		t.Errorf("events = %v, want only the definition without a site deleted", evs)
	}
	if exists(f.m.markerPath("gone")) {
		t.Error("marker of the deleted definition remains")
	}
}

func TestHosting_DeletedServiceIsDefinedAgainOnNextEnsure(t *testing.T) {
	f := newServicesFixture(t, true, false)
	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatal(err)
	}
	f.defs.mu.Lock()
	f.defs.approvalErr = fmt.Errorf("reading approval of svc:docs: %w", tsservice.ErrNotDefined)
	f.defs.mu.Unlock()

	f.m.Hosting("docs")
	f.m.waitRefresh(t)
	if h := f.m.Hosting("docs"); h.Status != "error" || !strings.Contains(h.Error, "not defined") {
		t.Errorf("Hosting = %+v, want an error saying the service is not defined", h)
	}

	f.defs.mu.Lock()
	f.defs.approvalErr = nil
	f.defs.mu.Unlock()
	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatal(err)
	}
	if n := countOf(f.ev.all(), "ensure docs"); n != 2 {
		t.Errorf("Ensure called %d times, want 2", n)
	}
	if h := f.m.Hosting("docs"); h.Error != "" {
		t.Errorf("Hosting = %+v, want no error after the service was defined again", h)
	}
}

func TestFlip_PrivateToPublic_RemainingServiceRefusesNode(t *testing.T) {
	f := newServicesFixture(t, true, false)
	f.useNodeFake()
	f.m.definitions = nil
	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatal(err)
	}

	setPublic(t, f.store, "docs", "d1", true)
	err := f.m.EnsureServer("docs")

	if !errors.Is(err, ErrServiceHoldsName) {
		t.Errorf("err = %v, want ErrServiceHoldsName", err)
	}
	if evs := f.ev.all(); countOf(evs, "start node docs") != 0 {
		t.Errorf("events = %v, want no node started while the service holds the name", evs)
	}
}

func TestEnsureServer_WaiterActsOnConfigChange(t *testing.T) {
	f := newServicesFixture(t, true, false)
	f.useNodeFake()
	f.defs.ensureErr = errors.New("service limit reached")
	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatal(err)
	}

	f.defs.ensureErr = nil
	g := f.gateEnsure()
	retry, waiter := make(chan error), make(chan error)
	go func() { retry <- f.m.EnsureServer("docs") }()
	<-g.entered
	setPublic(t, f.store, "docs", "d1", true)
	go func() { waiter <- f.m.EnsureServer("docs") }()
	time.Sleep(50 * time.Millisecond) // let the second call reach the wait
	close(g.release)
	if err := <-retry; err != nil {
		t.Fatal(err)
	}
	if err := <-waiter; err != nil {
		t.Fatal(err)
	}

	if ss := f.server(t, "docs"); ss.isService || !ss.isPublic {
		t.Errorf("site still private after the waiting call returned: %+v", ss)
	}
}

func TestEnsureServer_DefinitionRetryTakesNoExtraSlot(t *testing.T) {
	f := newServicesFixture(t, true, false)
	f.m.maxSites = 2
	if err := f.store.CreateSite("blog"); err != nil {
		t.Fatal(err)
	}
	f.defs.ensureErr = errors.New("service limit reached")
	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatal(err)
	}

	f.defs.ensureErr = nil
	g := f.gateEnsure()
	retry, blog := make(chan error), make(chan error)
	go func() { retry <- f.m.EnsureServer("docs") }()
	<-g.entered
	go func() { blog <- f.m.EnsureServer("blog") }()
	time.Sleep(50 * time.Millisecond) // let the second site reach the limit check
	close(g.release)
	if err := <-retry; err != nil {
		t.Fatal(err)
	}

	if err := <-blog; err != nil {
		t.Errorf("EnsureServer(blog) = %v, want the second of two slots", err)
	}
}

func TestStart_KnownServiceServesBeforeAPIAnswers(t *testing.T) {
	f := newServicesFixture(t, true, false)
	markFile(t, f, "docs")
	g := f.gateEnsure()
	done := make(chan error)
	go func() { done <- f.m.EnsureServer("docs") }()
	<-g.entered

	client := noRedirectClient()
	client.Timeout = 2 * time.Second
	resp, err := client.Get("http://" + f.host.addr(t, 443) + "/")
	if err != nil {
		t.Errorf("site not serving while the API call is pending: %v", err)
	} else {
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("status = %d, want %d", resp.StatusCode, http.StatusForbidden)
		}
	}

	close(g.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestEnsureServer_RetryFindingForeignServiceStopsListening(t *testing.T) {
	f := newServicesFixture(t, true, false)
	f.defs.ensureErr = errors.New("service limit reached")
	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatal(err)
	}

	f.defs.ensureErr = foreignErr()
	f.defs.deleteErr = foreignErr()
	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatalf("EnsureServer: %v", err)
	}

	f.allListenersClosed(t)
	if h := f.m.Hosting("docs"); h.Status != "error" || !strings.Contains(h.Error, "not created by this tspages instance") {
		t.Errorf("Hosting = %+v, want an error naming the foreign service", h)
	}
}
