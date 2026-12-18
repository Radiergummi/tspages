package multihost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"tspages/internal/storage"
	"tspages/internal/tsservice"

	"tailscale.com/ipn"
	ipnstore "tailscale.com/ipn/store"
	"tailscale.com/tailcfg"
)

type fakeDevices struct {
	ev        *events
	block     bool // Delete waits for its context to end
	deleteErr error

	mu    sync.Mutex
	calls int
}

func (d *fakeDevices) count() {
	d.mu.Lock()
	d.calls++
	d.mu.Unlock()
}

func (d *fakeDevices) callCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.calls
}

func (d *fakeDevices) Delete(ctx context.Context, nodeID string) error {
	d.count()
	d.ev.add("delete device " + nodeID)
	if d.block {
		<-ctx.Done()
		return ctx.Err()
	}
	return d.deleteErr
}

// useNodeFake makes node sites report their public flag and log closing.
func (f *servicesFixture) useNodeFake() {
	f.m.startNode = func(site string, public bool) (*siteServer, error) {
		f.ev.add("start node " + site)
		return &siteServer{isPublic: public, closer: func() error {
			f.ev.add("close node " + site)
			return nil
		}}, nil
	}
}

func setPublic(t *testing.T, store *storage.Store, site, id string, public bool) {
	t.Helper()
	if _, err := store.CreateDeployment(site, id); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkComplete(site, id); err != nil {
		t.Fatal(err)
	}
	if err := store.ActivateDeployment(site, id); err != nil {
		t.Fatal(err)
	}
	if err := store.WriteDeploymentConfig(site, id, storage.SiteConfig{Public: &public}); err != nil {
		t.Fatal(err)
	}
}

// writeState writes the site's tsnet state with one profile logged in as
// node id. An empty id leaves the state directory without a state file.
func writeState(t *testing.T, stateDir, site, id string) {
	t.Helper()
	dir := filepath.Join(stateDir, "sites", site)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if id == "" {
		return
	}
	writeProfiles(t, dir, "profile-a", ipn.LoginProfile{ID: "a", Key: "profile-a", NodeID: tailcfg.StableNodeID(id)})
}

// writeProfiles writes dir/tailscaled.state through tsnet's own FileStore.
func writeProfiles(t *testing.T, dir string, current ipn.StateKey, profiles ...ipn.LoginProfile) {
	t.Helper()
	st, err := ipnstore.NewFileStore(t.Logf, filepath.Join(dir, "tailscaled.state"))
	if err != nil {
		t.Fatal(err)
	}
	if len(profiles) > 0 {
		known := make(map[ipn.ProfileID]ipn.LoginProfile)
		for _, p := range profiles {
			known[p.ID] = p
		}
		b, err := json.Marshal(known)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.WriteState(ipn.KnownProfilesStateKey, b); err != nil {
			t.Fatal(err)
		}
	}
	if current != "" {
		if err := st.WriteState(ipn.CurrentProfileStateKey, []byte(current)); err != nil {
			t.Fatal(err)
		}
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func captureLogs(t *testing.T) *syncBuffer {
	t.Helper()
	buf := &syncBuffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return buf
}

// before reports whether a occurs in evs, and b occurs after it.
func before(evs []string, a, b string) bool {
	i, j := slices.Index(evs, a), slices.Index(evs, b)
	return i >= 0 && j > i
}

func countOf(evs []string, s string) int {
	n := 0
	for _, e := range evs {
		if e == s {
			n++
		}
	}
	return n
}

func (f *servicesFixture) server(t *testing.T, site string) *siteServer {
	t.Helper()
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	ss := f.m.servers[site]
	if ss == nil {
		t.Fatalf("site %q not running", site)
	}
	return ss
}

func (f *servicesFixture) allListenersClosed(t *testing.T) {
	t.Helper()
	f.host.mu.Lock()
	defer f.host.mu.Unlock()
	for port, ln := range f.host.listeners {
		if !ln.isClosed() {
			t.Errorf("service listener on port %d still open", port)
		}
	}
}

func TestFlip_PublicToPrivate_DeletesOldDevice(t *testing.T) {
	f := newServicesFixture(t, true, true)
	f.useNodeFake()
	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatal(err)
	}
	writeState(t, f.m.stateDir, "docs", "n9")
	f.defs.ensureErrs = []error{fmt.Errorf("creating svc:docs: %w", tsservice.ErrNameTaken)}

	setPublic(t, f.store, "docs", "d2", false)
	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatalf("EnsureServer: %v", err)
	}

	evs := f.ev.all()
	if !before(evs, "close node docs", "delete device n9") || !before(evs, "listen docs:443", "delete device n9") ||
		lastIndex(evs, "ensure docs") < lastIndex(evs, "delete device n9") {
		t.Errorf("events = %v, want close node and listen, delete device n9, then ensure", evs)
	}
	if exists(filepath.Join(f.m.stateDir, "sites", "docs")) {
		t.Error("state dir still exists")
	}
	if ss := f.server(t, "docs"); !ss.isService {
		t.Error("site not running as service")
	}
	if n := len(f.host.callList()); n != 2 {
		t.Errorf("ListenService called %d times, want 2", n)
	}
}

func TestFlip_PublicToPrivate_ListenFailureKeepsOldDevice(t *testing.T) {
	f := newServicesFixture(t, true, true)
	f.useNodeFake()
	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatal(err)
	}
	writeState(t, f.m.stateDir, "docs", "n9")

	f.host.listenErr = errors.New("untagged service host")
	setPublic(t, f.store, "docs", "d2", false)
	if err := f.m.EnsureServer("docs"); err == nil {
		t.Fatal("EnsureServer succeeded, want listen error")
	}

	evs := f.ev.all()
	if countOf(evs, "delete device n9") != 0 || countOf(evs, "ensure docs") != countOf(evs, "delete docs") {
		t.Errorf("events = %v, want old device kept and no service left defined", evs)
	}
	if exists(f.m.markerPath("docs")) {
		t.Error("service marker left although the site doesn't listen")
	}
	if !exists(filepath.Join(f.m.stateDir, "sites", "docs")) {
		t.Error("state dir was removed")
	}
}

func TestSiteNodeID(t *testing.T) {
	a := ipn.LoginProfile{ID: "a", Key: "profile-a", NodeID: "nA"}
	b := ipn.LoginProfile{ID: "b", Key: "profile-b", NodeID: "nB"}
	tests := []struct {
		name  string
		write func(dir string)
		want  string
	}{
		{"no state file", func(string) {}, ""},
		{"no profile", func(dir string) { writeProfiles(t, dir, "") }, ""},
		{"empty node ID", func(dir string) { writeProfiles(t, dir, "profile-a", ipn.LoginProfile{ID: "a", Key: "profile-a"}) }, ""},
		{"only profile", func(dir string) { writeProfiles(t, dir, "", a) }, "nA"},
		{"current profile", func(dir string) { writeProfiles(t, dir, "profile-b", a, b) }, "nB"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			tt.write(dir)
			got, err := siteNodeID(dir)
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("siteNodeID = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRemoveOldDevice_UsesStateFile(t *testing.T) {
	t.Run("logged in", func(t *testing.T) {
		f := newServicesFixture(t, true, false)
		writeState(t, f.m.stateDir, "docs", "nX")

		if _, err := f.m.removeOldDevice(context.Background(), "docs"); err != nil {
			t.Fatalf("removeOldDevice: %v", err)
		}

		if got, want := f.ev.all(), []string{"delete device nX"}; !slices.Equal(got, want) {
			t.Errorf("events = %v, want %v", got, want)
		}
		if exists(filepath.Join(f.m.stateDir, "sites", "docs")) {
			t.Error("state dir still exists")
		}
	})

	for name, write := range map[string]func(dir string){
		"no state file": func(string) {},
		"no profile":    func(dir string) { writeProfiles(t, dir, "") },
	} {
		t.Run(name, func(t *testing.T) {
			f := newServicesFixture(t, true, false)
			dir := filepath.Join(f.m.stateDir, "sites", "docs")
			writeState(t, f.m.stateDir, "docs", "")
			write(dir)

			if _, err := f.m.removeOldDevice(context.Background(), "docs"); err != nil {
				t.Fatalf("removeOldDevice: %v", err)
			}
			if n := f.devs.callCount(); n != 0 {
				t.Errorf("devices API called %d times, want 0", n)
			}
			if exists(dir) {
				t.Error("state dir still exists")
			}
		})
	}

	t.Run("no state dir", func(t *testing.T) {
		f := newServicesFixture(t, true, false)

		if _, err := f.m.removeOldDevice(context.Background(), "docs"); err != nil {
			t.Fatalf("removeOldDevice: %v", err)
		}
		if n := f.devs.callCount(); n != 0 {
			t.Errorf("devices API called %d times, want 0", n)
		}
	})
}

func TestRemoveOldDevice_NeverDeletesControlPlane(t *testing.T) {
	logs := captureLogs(t)
	f := newServicesFixture(t, true, false)
	writeState(t, f.m.stateDir, "docs", "nHost")

	if _, err := f.m.removeOldDevice(context.Background(), "docs"); err != nil {
		t.Fatalf("removeOldDevice: %v", err)
	}

	if n := f.devs.callCount(); n != 0 {
		t.Errorf("devices API called %d times, want 0", n)
	}
	if l := logs.String(); !strings.Contains(l, "level=WARN") || !strings.Contains(l, "nHost") {
		t.Errorf("no warning naming the node: %s", l)
	}
}

func TestRemoveOldDevice_DeleteFailsKeepsState(t *testing.T) {
	f := newServicesFixture(t, true, false)
	f.devs.deleteErr = fmt.Errorf("deleting: %w", tsservice.ErrMissingScope)
	writeState(t, f.m.stateDir, "docs", "n9")

	_, err := f.m.removeOldDevice(context.Background(), "docs")

	if !errors.Is(err, tsservice.ErrMissingScope) {
		t.Errorf("err = %v, want ErrMissingScope", err)
	}
	if !exists(filepath.Join(f.m.stateDir, "sites", "docs", "tailscaled.state")) {
		t.Error("state file removed although the device may remain")
	}
}

func TestRemoveOldDevice_NoDevicesAPI(t *testing.T) {
	f := newServicesFixture(t, true, false)
	f.m.devices = nil
	f.defs.ensureErr = fmt.Errorf("ensure svc:docs: %w", tsservice.ErrNameTaken)
	writeState(t, f.m.stateDir, "docs", "n9")

	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatalf("EnsureServer: %v", err)
	}

	if n := f.devs.callCount(); n != 0 {
		t.Errorf("devices API called %d times, want 0", n)
	}
	if !exists(filepath.Join(f.m.stateDir, "sites", "docs")) {
		t.Error("state dir removed")
	}
	if evs := f.ev.all(); !slices.Contains(evs, "ensure docs") {
		t.Errorf("events = %v, want ensure", evs)
	}
	if ss := f.server(t, "docs"); !errors.Is(ss.defErr, tsservice.ErrNameTaken) {
		t.Errorf("defErr = %v, want ErrNameTaken", ss.defErr)
	}
}

func TestFlip_PrivateToPublic_DeletesDefinition(t *testing.T) {
	f := newServicesFixture(t, true, false)
	f.useNodeFake()
	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(f.m.stateDir, "services", "docs")
	if got, err := f.m.markedServices(); err != nil || !slices.Equal(got, []string{"docs"}) {
		t.Fatalf("markedServices = %v, %v; want [docs]", got, err)
	}

	setPublic(t, f.store, "docs", "d1", true)
	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatalf("EnsureServer: %v", err)
	}

	f.allListenersClosed(t)
	evs := f.ev.all()
	if !before(evs, "delete docs", "start node docs") {
		t.Errorf("events = %v, want definition deleted before node start", evs)
	}
	if exists(marker) {
		t.Error("service marker still exists")
	}
	if ss := f.server(t, "docs"); ss.isService || !ss.isPublic {
		t.Errorf("site not running as public node: %+v", ss)
	}
}

func TestFlip_RoundTrip(t *testing.T) {
	f := newServicesFixture(t, true, true)
	f.useNodeFake()
	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatal(err)
	}
	writeState(t, f.m.stateDir, "docs", "n9")

	setPublic(t, f.store, "docs", "d2", false)
	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatal(err)
	}
	setPublic(t, f.store, "docs", "d3", true)
	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatal(err)
	}

	if n := f.m.RunningCount(); n != 1 {
		t.Errorf("running = %d, want 1", n)
	}
	if ss := f.server(t, "docs"); ss.isService || !ss.isPublic {
		t.Errorf("site not running as public node: %+v", ss)
	}
	f.allListenersClosed(t)
	if exists(filepath.Join(f.m.stateDir, "services", "docs")) {
		t.Error("service marker still exists")
	}
	evs := f.ev.all()
	if n := countOf(evs, "delete docs"); n != 1 {
		t.Errorf("Definitions.Delete called %d times, want 1 (events %v)", n, evs)
	}
	if n := countOf(evs, "delete device n9"); n != 1 {
		t.Errorf("Devices.Delete called %d times, want 1 (events %v)", n, evs)
	}
}

func TestStopServer_ServiceSite_DeletesDefinition(t *testing.T) {
	t.Run("ok", func(t *testing.T) {
		f := newServicesFixture(t, true, false)
		if err := f.m.EnsureServer("docs"); err != nil {
			t.Fatal(err)
		}

		if err := f.m.StopServer("docs"); err != nil {
			t.Fatalf("StopServer: %v", err)
		}

		f.allListenersClosed(t)
		if evs := f.ev.all(); !slices.Contains(evs, "delete docs") {
			t.Errorf("events = %v, want definition deleted", evs)
		}
		if exists(filepath.Join(f.m.stateDir, "services", "docs")) {
			t.Error("service marker still exists")
		}
	})

	t.Run("delete fails", func(t *testing.T) {
		logs := captureLogs(t)
		f := newServicesFixture(t, true, false)
		f.defs.deleteErr = errors.New("boom")
		if err := f.m.EnsureServer("docs"); err != nil {
			t.Fatal(err)
		}

		if err := f.m.StopServer("docs"); err != nil {
			t.Fatalf("StopServer: %v", err)
		}

		if l := logs.String(); !strings.Contains(l, "level=WARN") || !strings.Contains(l, "boom") {
			t.Errorf("delete error not logged: %s", l)
		}
		if !exists(filepath.Join(f.m.stateDir, "services", "docs")) {
			t.Error("service marker removed although the definition remains")
		}
	})
}

func TestStartExisting_MigratesOldNodes(t *testing.T) {
	f := newServicesFixture(t, true, false)
	writeState(t, f.m.stateDir, "docs", "n9")
	f.defs.ensureErrs = []error{fmt.Errorf("creating svc:docs: %w", tsservice.ErrNameTaken)}

	if err := f.m.StartExistingSites(); err != nil {
		t.Fatal(err)
	}

	if evs := f.ev.all(); !before(evs, "listen docs:443", "delete device n9") || lastIndex(evs, "ensure docs") < lastIndex(evs, "delete device n9") {
		t.Errorf("events = %v, want listen, device deleted, then ensure", evs)
	}
	resp, err := noRedirectClient().Get("http://" + f.host.addr(t, 443) + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("status = %d, want %d", resp.StatusCode, http.StatusForbidden)
	}
}

func TestStartExisting_HungAPIDoesNotBlockOtherSites(t *testing.T) {
	f := newServicesFixture(t, true, false)
	f.devs.block = true
	f.m.apiTimeout = 50 * time.Millisecond
	if err := f.store.CreateSite("blog"); err != nil {
		t.Fatal(err)
	}
	writeState(t, f.m.stateDir, "docs", "n1")
	writeState(t, f.m.stateDir, "blog", "n2")

	start := time.Now()
	if err := f.m.StartExistingSites(); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d >= 2*f.m.apiTimeout {
		t.Errorf("StartExistingSites took %v, want < %v", d, 2*f.m.apiTimeout)
	}

	for _, site := range []string{"docs", "blog"} {
		if !slices.Contains(f.host.callList(), listenCall{site, 443, true}) {
			t.Errorf("site %q not listening", site)
		}
	}
}

func TestStartExisting_SecondRunNoDeletes(t *testing.T) {
	f := newServicesFixture(t, true, false)
	writeState(t, f.m.stateDir, "docs", "n9")
	if err := f.m.StartExistingSites(); err != nil {
		t.Fatal(err)
	}
	if n := f.devs.callCount(); n != 1 {
		t.Fatalf("devices API called %d times on migration, want 1", n)
	}
	f.m.Close()

	m := New(f.cfg)
	t.Cleanup(m.Close)
	if err := m.StartExistingSites(); err != nil {
		t.Fatal(err)
	}

	if n := f.devs.callCount(); n != 1 {
		t.Errorf("devices API called %d times in total, want 1", n)
	}
	if !m.IsRunning("docs") {
		t.Error("site not running after restart")
	}
}

func TestStartExisting_MaxSitesLeavesNoDefinition(t *testing.T) {
	f := newServicesFixture(t, true, false)
	f.m.maxSites = 2
	for _, site := range []string{"blog", "wiki"} {
		if err := f.store.CreateSite(site); err != nil {
			t.Fatal(err)
		}
	}

	if err := f.m.StartExistingSites(); err != nil {
		t.Fatal(err)
	}

	if n := f.m.RunningCount(); n != 2 {
		t.Fatalf("running = %d, want 2", n)
	}
	marked, err := f.m.markedServices()
	if err != nil {
		t.Fatal(err)
	}
	evs := f.ev.all()
	for _, site := range []string{"docs", "blog", "wiki"} {
		if f.m.IsRunning(site) {
			continue
		}
		if slices.Contains(marked, site) {
			t.Errorf("marker left for refused site %q", site)
		}
		if countOf(evs, "ensure "+site) != countOf(evs, "delete "+site) {
			t.Errorf("definition left for refused site %q (events %v)", site, evs)
		}
	}
}

func markFile(t *testing.T, f *servicesFixture, site string) {
	t.Helper()
	if err := f.m.markService(site); err != nil {
		t.Fatal(err)
	}
}

func TestModeOff_WithAPI_DeletesManagedDefinitions(t *testing.T) {
	f := newServicesFixture(t, false, false)
	f.useNodeFake()
	if err := f.store.CreateSite("blog"); err != nil {
		t.Fatal(err)
	}
	f.defs.managed = []string{"docs"}
	markFile(t, f, "blog")

	if err := f.m.StartExistingSites(); err != nil {
		t.Fatal(err)
	}

	evs := f.ev.all()
	for _, site := range []string{"docs", "blog"} {
		if !before(evs, "delete "+site, "start node docs") || !before(evs, "delete "+site, "start node blog") {
			t.Errorf("events = %v, want delete %s before any node starts", evs, site)
		}
		if exists(f.m.markerPath(site)) {
			t.Errorf("marker of %s remains", site)
		}
		if !f.m.IsRunning(site) {
			t.Errorf("site %s not running", site)
		}
	}
}

func TestModeOff_NoAPI_RefusesMarkedSite(t *testing.T) {
	f := newServicesFixture(t, false, false)
	f.useNodeFake()
	f.m.definitions = nil
	if err := f.store.CreateSite("blog"); err != nil {
		t.Fatal(err)
	}
	markFile(t, f, "docs")

	err := f.m.EnsureServer("docs")

	if !errors.Is(err, ErrServiceHoldsName) {
		t.Fatalf("err = %v, want ErrServiceHoldsName", err)
	}
	if !strings.Contains(err.Error(), "svc:docs") || !strings.Contains(err.Error(), f.m.markerPath("docs")) {
		t.Errorf("err = %q, want it to name svc:docs and the marker", err)
	}
	if err := f.m.EnsureServer("blog"); err != nil {
		t.Errorf("unmarked site: %v", err)
	}
	if f.m.IsRunning("docs") || !f.m.IsRunning("blog") {
		t.Error("want docs refused and blog running")
	}
}

func TestModeOff_APIError_KeepsMarkers(t *testing.T) {
	f := newServicesFixture(t, false, false)
	f.useNodeFake()
	f.defs.deleteErr = errors.New("boom")
	markFile(t, f, "docs")

	if err := f.m.StartExistingSites(); err != nil {
		t.Fatal(err)
	}

	if !exists(f.m.markerPath("docs")) {
		t.Error("marker removed although Delete failed")
	}
	if f.m.IsRunning("docs") {
		t.Error("site started although its service still holds the name")
	}
	if err := f.m.EnsureServer("docs"); !errors.Is(err, ErrServiceHoldsName) {
		t.Errorf("err = %v, want ErrServiceHoldsName", err)
	}
}

func TestModeOff_ForeignService_ReleasesMarker(t *testing.T) {
	f := newServicesFixture(t, false, false)
	f.useNodeFake()
	f.defs.deleteErr = fmt.Errorf("svc:docs: %w", tsservice.ErrForeign)
	markFile(t, f, "docs")

	if err := f.m.StartExistingSites(); err != nil {
		t.Fatal(err)
	}

	if exists(f.m.markerPath("docs")) {
		t.Error("marker kept for a service this instance didn't create")
	}
	if !f.m.IsRunning("docs") {
		t.Error("site not started")
	}
}

func TestStop_ForeignService_ReleasesMarker(t *testing.T) {
	f := newServicesFixture(t, true, false)
	f.defs.ensureErr = fmt.Errorf("svc:docs: %w", tsservice.ErrForeign)
	f.defs.deleteErr = f.defs.ensureErr
	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatal(err)
	}
	if h := f.m.Hosting("docs"); h.Status != "error" || !strings.Contains(h.Error, "not created by this tspages instance") {
		t.Errorf("Hosting = %+v, want an error naming the foreign service", h)
	}

	if err := f.m.StopServer("docs"); err != nil {
		t.Fatalf("StopServer: %v", err)
	}
	if exists(f.m.markerPath("docs")) {
		t.Error("marker kept for a service this instance didn't create")
	}
}

func TestModeOff_NoMarkers(t *testing.T) {
	f := newServicesFixture(t, false, false)
	f.useNodeFake()

	if err := f.m.StartExistingSites(); err != nil {
		t.Fatal(err)
	}

	if evs := f.ev.all(); countOf(evs, "list") != 1 || countOf(evs, "delete docs") != 0 || len(evs) != 2 {
		t.Errorf("events = %v, want one list and the node start", evs)
	}
	if !f.m.IsRunning("docs") {
		t.Error("site not running")
	}
}

func TestStart_PublicSiteWithMarker_DeletesDefinitionFirst(t *testing.T) {
	f := newServicesFixture(t, true, true)
	f.useNodeFake()
	markFile(t, f, "docs")

	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatalf("EnsureServer: %v", err)
	}

	if evs := f.ev.all(); !before(evs, "delete docs", "start node docs") {
		t.Errorf("events = %v, want definition deleted before the node starts", evs)
	}
	if exists(f.m.markerPath("docs")) {
		t.Error("service marker still exists")
	}
}

func TestModeOff_MissingScopeWithoutMarkers_LogsDebug(t *testing.T) {
	scopeErr := fmt.Errorf("listing services: %w \"services\"", tsservice.ErrMissingScope)

	t.Run("no markers", func(t *testing.T) {
		logs := captureLogs(t)
		f := newServicesFixture(t, false, false)
		f.useNodeFake()
		f.defs.listErr = scopeErr

		if err := f.m.StartExistingSites(); err != nil {
			t.Fatal(err)
		}
		if l := logs.String(); strings.Contains(l, "level=WARN") {
			t.Errorf("missing scope without markers logged a warning: %s", l)
		}
	})

	t.Run("with marker", func(t *testing.T) {
		logs := captureLogs(t)
		f := newServicesFixture(t, false, false)
		f.useNodeFake()
		f.defs.listErr = scopeErr
		markFile(t, f, "docs")

		if err := f.m.StartExistingSites(); err != nil {
			t.Fatal(err)
		}
		if l := logs.String(); !strings.Contains(l, "level=WARN msg=\"listing service definitions failed\"") {
			t.Errorf("missing scope with a marker not warned: %s", l)
		}
	})
}

func TestModeOff_WithAPI_KeepsOtherInstancesDefinitions(t *testing.T) {
	f := newServicesFixture(t, false, false)
	f.useNodeFake()
	f.defs.managed = []string{"docs", "other"}

	if err := f.m.StartExistingSites(); err != nil {
		t.Fatal(err)
	}

	evs := f.ev.all()
	if countOf(evs, "delete docs") != 1 {
		t.Errorf("events = %v, want the local site's definition deleted", evs)
	}
	if countOf(evs, "delete other") != 0 {
		t.Errorf("events = %v, want no delete of a site this instance doesn't have", evs)
	}
}

func TestServicesMode_StopNotRunningSiteDeletesDefinition(t *testing.T) {
	f := newServicesFixture(t, true, false)
	markFile(t, f, "docs")

	if err := f.m.StopServer("docs"); err != nil {
		t.Fatal(err)
	}

	if countOf(f.ev.all(), "delete docs") != 1 {
		t.Errorf("events = %v, want the definition deleted", f.ev.all())
	}
	if exists(f.m.markerPath("docs")) {
		t.Error("marker remains")
	}
}

// blockingEnsureDefs blocks Ensure until release is closed.
type blockingEnsureDefs struct {
	*fakeDefs
	entered chan struct{}
	release chan struct{}
}

func (d *blockingEnsureDefs) Ensure(ctx context.Context, site string) error {
	close(d.entered)
	<-d.release
	return d.fakeDefs.Ensure(ctx, site)
}

func TestServicesMode_StopDuringDefinitionRetryDeletesDefinition(t *testing.T) {
	f := newServicesFixture(t, true, false)
	f.defs.ensureErr = errors.New("service limit reached")
	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatal(err)
	}

	f.defs.ensureErr = nil
	bd := &blockingEnsureDefs{fakeDefs: f.defs, entered: make(chan struct{}), release: make(chan struct{})}
	f.m.definitions = bd
	done := make(chan error)
	go func() { done <- f.m.EnsureServer("docs") }()
	<-bd.entered
	if err := f.m.StopServer("docs"); err != nil {
		t.Fatal(err)
	}
	close(bd.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	evs := f.ev.all()
	lastEnsure, lastDelete := -1, -1
	for i, e := range evs {
		switch e {
		case "ensure docs":
			lastEnsure = i
		case "delete docs":
			lastDelete = i
		}
	}
	if lastDelete < lastEnsure {
		t.Errorf("events = %v, want the definition deleted after the retry recreated it", evs)
	}
	if exists(f.m.markerPath("docs")) {
		t.Error("marker remains")
	}
}
