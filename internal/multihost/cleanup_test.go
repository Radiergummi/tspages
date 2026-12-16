package multihost

import (
	"context"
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
)

type fakeDevices struct {
	ev     *events
	findID string
	found  bool
	block  bool // Delete waits for its context to end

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
	return nil
}

func (d *fakeDevices) Find(_ context.Context, name string, tags []string) (string, bool, error) {
	d.count()
	d.ev.add(fmt.Sprintf("find %s %v", name, tags))
	return d.findID, d.found, nil
}

// useNodeFake makes node sites report their public flag and log closing.
func (f *servicesFixture) useNodeFake() {
	f.m.startNode = func(site string) (*siteServer, error) {
		merged, _ := f.store.ResolveConfig(site, f.m.defaults)
		public := merged.Public != nil && *merged.Public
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

func writeNodeID(t *testing.T, stateDir, site, id string) {
	t.Helper()
	dir := filepath.Join(stateDir, "sites", site)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if id == "" {
		return
	}
	if err := os.WriteFile(filepath.Join(dir, "node-id"), []byte(id), 0o600); err != nil {
		t.Fatal(err)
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
	writeNodeID(t, f.m.stateDir, "docs", "n9")

	setPublic(t, f.store, "docs", "d2", false)
	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatalf("EnsureServer: %v", err)
	}

	evs := f.ev.all()
	if !before(evs, "close node docs", "delete device n9") || !before(evs, "delete device n9", "ensure docs") {
		t.Errorf("events = %v, want close node, delete device n9, then ensure", evs)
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

func TestRemoveOldDevice_FallsBackToFind(t *testing.T) {
	t.Run("found", func(t *testing.T) {
		f := newServicesFixture(t, true, false)
		f.devs.findID, f.devs.found = "nX", true
		writeNodeID(t, f.m.stateDir, "docs", "")

		if err := f.m.removeOldDevice(context.Background(), "docs"); err != nil {
			t.Fatalf("removeOldDevice: %v", err)
		}

		want := []string{"find docs." + testSuffix + " [tag:pages]", "delete device nX"}
		if got := f.ev.all(); !slices.Equal(got, want) {
			t.Errorf("events = %v, want %v", got, want)
		}
		if exists(filepath.Join(f.m.stateDir, "sites", "docs")) {
			t.Error("state dir still exists")
		}
	})

	t.Run("not found", func(t *testing.T) {
		logs := captureLogs(t)
		f := newServicesFixture(t, true, false)
		writeNodeID(t, f.m.stateDir, "docs", "")

		if err := f.m.removeOldDevice(context.Background(), "docs"); err != nil {
			t.Fatalf("removeOldDevice: %v", err)
		}

		want := []string{"find docs." + testSuffix + " [tag:pages]"}
		if got := f.ev.all(); !slices.Equal(got, want) {
			t.Errorf("events = %v, want %v", got, want)
		}
		if l := logs.String(); !strings.Contains(l, "level=WARN") || !strings.Contains(l, "docs."+testSuffix) {
			t.Errorf("no warning naming the device: %s", l)
		}
	})

	t.Run("no state dir", func(t *testing.T) {
		f := newServicesFixture(t, true, false)

		if err := f.m.removeOldDevice(context.Background(), "docs"); err != nil {
			t.Fatalf("removeOldDevice: %v", err)
		}
		if n := f.devs.callCount(); n != 0 {
			t.Errorf("devices API called %d times, want 0", n)
		}
	})
}

func TestRemoveOldDevice_NoDevicesAPI(t *testing.T) {
	f := newServicesFixture(t, true, false)
	f.m.devices = nil
	f.defs.ensureErr = fmt.Errorf("ensure svc:docs: %w", tsservice.ErrNameTaken)
	writeNodeID(t, f.m.stateDir, "docs", "n9")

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
	writeNodeID(t, f.m.stateDir, "docs", "n9")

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
	writeNodeID(t, f.m.stateDir, "docs", "n9")

	if err := f.m.StartExistingSites(); err != nil {
		t.Fatal(err)
	}

	if evs := f.ev.all(); !before(evs, "delete device n9", "ensure docs") {
		t.Errorf("events = %v, want device deleted before ensure", evs)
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
	writeNodeID(t, f.m.stateDir, "docs", "n1")
	writeNodeID(t, f.m.stateDir, "blog", "n2")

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
	writeNodeID(t, f.m.stateDir, "docs", "n9")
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
