package multihost

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tspages/internal/auth"
	"tspages/internal/serve"
	"tspages/internal/storage"
	"tspages/internal/tsservice"
)

const testSuffix = "example.ts.net"

// events records the order of fake host and definition calls.
type events struct {
	mu   sync.Mutex
	list []string
}

func (e *events) add(s string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.list = append(e.list, s)
}

func (e *events) all() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.list...)
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type listenCall struct {
	site         string
	port         uint16
	terminateTLS bool
}

type trackedListener struct {
	net.Listener
	mu     sync.Mutex
	closed bool
}

func (l *trackedListener) Close() error {
	l.mu.Lock()
	l.closed = true
	l.mu.Unlock()
	return l.Listener.Close()
}

func (l *trackedListener) isClosed() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.closed
}

type fakeHost struct {
	ev        *events
	mu        sync.Mutex
	calls     []listenCall
	listeners map[uint16]*trackedListener
	closed    bool
	listenErr error
}

func (h *fakeHost) ListenService(site string, port uint16, terminateTLS bool) (net.Listener, string, error) {
	if h.listenErr != nil {
		return nil, "", h.listenErr
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, "", err
	}
	tl := &trackedListener{Listener: ln}
	h.mu.Lock()
	h.calls = append(h.calls, listenCall{site, port, terminateTLS})
	if h.listeners == nil {
		h.listeners = make(map[uint16]*trackedListener)
	}
	h.listeners[port] = tl
	h.mu.Unlock()
	h.ev.add(fmt.Sprintf("listen %s:%d", site, port))
	return tl, site + "." + testSuffix, nil
}

func (h *fakeHost) NodeID(context.Context) (string, error) { return "nHost", nil }

func (h *fakeHost) Close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	return nil
}

func (h *fakeHost) callList() []listenCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]listenCall(nil), h.calls...)
}

func (h *fakeHost) addr(t *testing.T, port uint16) string {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	ln, ok := h.listeners[port]
	if !ok {
		t.Fatalf("no listener on service port %d", port)
	}
	return ln.Addr().String()
}

type fakeDefs struct {
	ev         *events
	ensureErr  error
	ensureErrs []error // answers of the next Ensure calls, before ensureErr applies
	deleteErr  error
	listErr    error
	managed    []string

	mu          sync.Mutex
	approval    tsservice.Approval
	approvalErr error
	approvals   int
}

func (d *fakeDefs) Ensure(_ context.Context, site string) error {
	d.ev.add("ensure " + site)
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.ensureErrs) > 0 {
		err := d.ensureErrs[0]
		d.ensureErrs = d.ensureErrs[1:]
		return err
	}
	return d.ensureErr
}

func (d *fakeDefs) Delete(_ context.Context, site string) error {
	d.ev.add("delete " + site)
	return d.deleteErr
}

func (d *fakeDefs) ListManaged(context.Context) ([]string, error) {
	d.ev.add("list")
	return d.managed, d.listErr
}

func (d *fakeDefs) Approval(_ context.Context, site, _ string) (tsservice.Approval, error) {
	d.ev.add("approval " + site)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.approvals++
	if d.approvalErr != nil {
		return tsservice.Unknown, d.approvalErr
	}
	if d.approval == "" {
		return tsservice.Approved, nil
	}
	return d.approval, nil
}

type errWhoIs struct{}

func (errWhoIs) WhoIs(context.Context, string) (*auth.WhoIsResult, error) {
	return nil, errors.New("peer not found")
}

type servicesFixture struct {
	m       *Manager
	store   *storage.Store
	dataDir string
	host    *fakeHost
	defs    *fakeDefs
	devs    *fakeDevices
	ev      *events
	nodes   *startLog
	cfg     ManagerConfig
}

func newServicesFixture(t *testing.T, services, public bool) *servicesFixture {
	t.Helper()
	ev := &events{}
	host := &fakeHost{ev: ev}
	defs := &fakeDefs{ev: ev}
	devs := &fakeDevices{ev: ev}
	dataDir := t.TempDir()
	store := storage.New(dataDir)
	cfg := ManagerConfig{
		Store:       store,
		StateDir:    t.TempDir(),
		Tags:        []string{"tag:pages"},
		DNSSuffix:   testSuffix,
		MaxSites:    10,
		Services:    services,
		Host:        host,
		HostWhoIs:   errWhoIs{},
		Definitions: defs,
		Devices:     devs,
		BuildStack: func(_ string, _ *serve.Handler, whoIs auth.WhoIsClient, _ bool) http.Handler {
			return auth.Middleware(whoIs, "example.com/cap/pages")(http.NotFoundHandler())
		},
	}
	m := New(cfg)
	nodes := &startLog{}
	m.startNode = func(site string, _ bool) (*siteServer, error) { return nodes.starter()(site) }

	if err := store.CreateSite("docs"); err != nil {
		t.Fatal(err)
	}
	if public {
		setPublic(t, store, "docs", "d1", true)
	}
	t.Cleanup(m.Close)
	return &servicesFixture{m: m, store: store, dataDir: dataDir, host: host, defs: defs, devs: devs, ev: ev, nodes: nodes, cfg: cfg}
}

func noRedirectClient() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func TestServicesMode_PrivateSiteUsesService(t *testing.T) {
	f := newServicesFixture(t, true, false)

	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatalf("EnsureServer: %v", err)
	}

	got := f.host.callList()
	want := []listenCall{{"docs", 443, true}, {"docs", 80, false}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("ListenService calls = %v, want %v", got, want)
	}
	evs := f.ev.all()
	if !before(evs, "ensure docs", "listen docs:443") {
		t.Errorf("events = %v, want a new service site to ask the API before it listens", evs)
	}
	if f.nodes.count() != 0 {
		t.Errorf("node starter called %d times, want 0", f.nodes.count())
	}
}

func TestServicesMode_PublicSiteUsesNode(t *testing.T) {
	f := newServicesFixture(t, true, true)

	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatalf("EnsureServer: %v", err)
	}

	if f.nodes.count() != 1 {
		t.Errorf("node starter called %d times, want 1", f.nodes.count())
	}
	if evs := f.ev.all(); len(evs) != 0 {
		t.Errorf("host/definitions touched: %v", evs)
	}
}

func TestServicesMode_Off_UsesNodes(t *testing.T) {
	f := newServicesFixture(t, false, false)

	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatalf("EnsureServer: %v", err)
	}

	if f.nodes.count() != 1 {
		t.Errorf("node starter called %d times, want 1", f.nodes.count())
	}
	if evs := f.ev.all(); len(evs) != 0 {
		t.Errorf("host/definitions touched: %v", evs)
	}
}

func TestServiceSite_RedirectsHTTP(t *testing.T) {
	f := newServicesFixture(t, true, false)
	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatalf("EnsureServer: %v", err)
	}

	resp, err := noRedirectClient().Get("http://" + f.host.addr(t, 80) + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	if resp.StatusCode != http.StatusPermanentRedirect {
		t.Errorf("status = %d, want %d", resp.StatusCode, http.StatusPermanentRedirect)
	}
	if loc, want := resp.Header.Get("Location"), "https://docs."+testSuffix+"/"; loc != want {
		t.Errorf("Location = %q, want %q", loc, want)
	}
}

func TestServiceSite_UnknownCallerForbidden(t *testing.T) {
	f := newServicesFixture(t, true, false)
	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatalf("EnsureServer: %v", err)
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

func TestServiceSite_CloseKeepsHost(t *testing.T) {
	f := newServicesFixture(t, true, false)
	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatalf("EnsureServer: %v", err)
	}

	if err := f.m.StopServer("docs"); err != nil {
		t.Fatalf("StopServer: %v", err)
	}

	for _, port := range []uint16{443, 80} {
		f.host.mu.Lock()
		ln := f.host.listeners[port]
		f.host.mu.Unlock()
		// Serve closes the listener itself if Shutdown ran before it started.
		deadline := time.Now().Add(2 * time.Second)
		for !ln.isClosed() && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if !ln.isClosed() {
			t.Errorf("listener on port %d not closed", port)
		}
	}
	f.host.mu.Lock()
	closed := f.host.closed
	f.host.mu.Unlock()
	if closed {
		t.Error("host was closed")
	}
}

func TestServiceSite_EnsureErrorStillListens(t *testing.T) {
	buf := &syncBuffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	f := newServicesFixture(t, true, false)
	f.defs.ensureErr = fmt.Errorf("ensure svc:docs: %w", tsservice.ErrNameTaken)

	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatalf("EnsureServer: %v", err)
	}

	if n := len(f.host.callList()); n != 2 {
		t.Errorf("ListenService called %d times, want 2", n)
	}
	f.m.mu.Lock()
	ss := f.m.servers["docs"]
	f.m.mu.Unlock()
	if ss == nil || !ss.isService {
		t.Fatalf("site not running as service: %+v", ss)
	}
	if !errors.Is(ss.defErr, tsservice.ErrNameTaken) {
		t.Errorf("defErr = %v, want ErrNameTaken", ss.defErr)
	}
	if logs := buf.String(); !strings.Contains(logs, "level=WARN") || !strings.Contains(logs, "site=docs") {
		t.Errorf("no warning logged for site: %s", logs)
	}
}

// overlapDetector fails the test when calls into tsnet's serve config overlap.
type overlapDetector struct {
	t      *testing.T
	active atomic.Int32
}

func (d *overlapDetector) enter() {
	if d.active.Add(1) > 1 {
		d.t.Error("concurrent serve config access")
	}
	time.Sleep(2 * time.Millisecond)
	d.active.Add(-1)
}

type detectingListener struct {
	net.Listener
	d *overlapDetector
}

func (l *detectingListener) Close() error {
	l.d.enter()
	return l.Listener.Close()
}

func TestTSNetHost_SerialisesListenAndClose(t *testing.T) {
	d := &overlapDetector{t: t}
	h := &tsnetHost{listen: func(site string, _ uint16, _ bool) (net.Listener, string, error) {
		d.enter()
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, "", err
		}
		return &detectingListener{Listener: ln, d: d}, site + "." + testSuffix, nil
	}}

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			ln, _, err := h.ListenService(fmt.Sprintf("site%d", i), 443, true)
			if err != nil {
				t.Error(err)
				return
			}
			if err := ln.Close(); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
}

func (m *Manager) waitRefresh(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		m.approvalMu.Lock()
		n := len(m.refreshing)
		m.approvalMu.Unlock()
		if n == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("approval refresh did not finish")
		}
		time.Sleep(time.Millisecond)
	}
}

func (d *fakeDefs) approvalCalls() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.approvals
}

func TestServiceStatus(t *testing.T) {
	tests := []struct {
		name  string
		setup func(f *servicesFixture)
		want  string
	}{
		{"node", func(f *servicesFixture) {}, "node"},
		{"approved", func(f *servicesFixture) { f.defs.approval = tsservice.Approved }, "approved"},
		{"pending", func(f *servicesFixture) { f.defs.approval = tsservice.Pending }, "pending"},
		{"name-taken", func(f *servicesFixture) {
			f.defs.ensureErr = fmt.Errorf("creating svc:docs: %w", tsservice.ErrNameTaken)
		}, "name-taken"},
		{"error", func(f *servicesFixture) { f.defs.ensureErr = errors.New("service limit reached") }, "error"},
		{"unknown without API", func(f *servicesFixture) { f.m.definitions = nil }, "unknown"},
		{"unknown on lookup failure", func(f *servicesFixture) { f.defs.approvalErr = errors.New("boom") }, "unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newServicesFixture(t, true, tt.name == "node")
			tt.setup(f)
			if err := f.m.EnsureServer("docs"); err != nil {
				t.Fatalf("EnsureServer: %v", err)
			}
			f.m.Hosting("docs")
			f.m.waitRefresh(t)
			if got := f.m.Hosting("docs").Status; got != tt.want {
				t.Errorf("ServiceStatus = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestServiceStatus_NotRunningOrOff(t *testing.T) {
	f := newServicesFixture(t, true, false)
	if got := f.m.Hosting("docs").Status; got != "unknown" {
		t.Errorf("stopped site: ServiceStatus = %q, want unknown", got)
	}
	off := newServicesFixture(t, false, false)
	if err := off.m.EnsureServer("docs"); err != nil {
		t.Fatal(err)
	}
	if got := off.m.Hosting("docs").Status; got != "" {
		t.Errorf("services off: ServiceStatus = %q, want empty", got)
	}
	if n := off.defs.approvalCalls(); n != 0 {
		t.Errorf("services off made %d approval calls, want 0", n)
	}
}

type blockingDefs struct {
	*fakeDefs
	release chan struct{}
}

func (d *blockingDefs) Approval(ctx context.Context, site, id string) (tsservice.Approval, error) {
	<-d.release
	return d.fakeDefs.Approval(ctx, site, id)
}

func TestServiceStatus_NeverBlocksAndRefreshesOnce(t *testing.T) {
	f := newServicesFixture(t, true, false)
	bd := &blockingDefs{fakeDefs: f.defs, release: make(chan struct{})}
	f.m.definitions = bd
	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	got := make([]string, 20)
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i] = f.m.Hosting("docs").Status
		}()
	}
	wg.Wait() // would hang if a call waited on the blocked API
	for _, g := range got {
		if g != "unknown" {
			t.Fatalf("cold cache: ServiceStatus = %q, want unknown", g)
		}
	}

	close(bd.release)
	f.m.waitRefresh(t)
	if n := f.defs.approvalCalls(); n != 1 {
		t.Errorf("approval calls = %d, want exactly 1", n)
	}
	if got := f.m.Hosting("docs").Status; got != "approved" {
		t.Errorf("after refresh: ServiceStatus = %q, want approved", got)
	}
}

func TestServiceStatus_ServesStaleWhileRefreshing(t *testing.T) {
	f := newServicesFixture(t, true, false)
	now := time.Now()
	f.m.now = func() time.Time { return now }
	f.defs.approval = tsservice.Pending
	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatal(err)
	}
	f.m.Hosting("docs")
	f.m.waitRefresh(t)

	for range 3 {
		if got := f.m.Hosting("docs").Status; got != "pending" {
			t.Fatalf("ServiceStatus = %q, want pending", got)
		}
	}
	if n := f.defs.approvalCalls(); n != 1 {
		t.Fatalf("approval calls = %d, want 1 within the cache window", n)
	}

	f.defs.mu.Lock()
	f.defs.approval = tsservice.Approved
	f.defs.mu.Unlock()
	now = now.Add(31 * time.Second)
	if got := f.m.Hosting("docs").Status; got != "pending" {
		t.Errorf("expired entry: ServiceStatus = %q, want the stale pending", got)
	}
	f.m.waitRefresh(t)
	if got := f.m.Hosting("docs").Status; got != "approved" {
		t.Errorf("after refresh: ServiceStatus = %q, want approved", got)
	}
}

func TestServiceStatus_StopDropsCache(t *testing.T) {
	f := newServicesFixture(t, true, false)
	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatal(err)
	}
	f.m.Hosting("docs")
	f.m.waitRefresh(t)
	if err := f.m.StopServer("docs"); err != nil {
		t.Fatal(err)
	}
	f.m.approvalMu.Lock()
	_, ok := f.m.approvals["docs"]
	f.m.approvalMu.Unlock()
	if ok {
		t.Error("approval cache entry survived StopServer")
	}
}

func TestHostingError(t *testing.T) {
	f := newServicesFixture(t, true, false)
	f.defs.ensureErr = errors.New("service limit reached")
	if got := f.m.Hosting("docs").Error; got != "" {
		t.Errorf("stopped site: ServiceError = %q, want empty", got)
	}
	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatal(err)
	}
	if got := f.m.Hosting("docs").Error; !strings.Contains(got, "service limit reached") {
		t.Errorf("ServiceError = %q, want the Ensure error", got)
	}
}

func TestEnsureServer_RetriesFailedDefinition(t *testing.T) {
	f := newServicesFixture(t, true, false)
	f.defs.ensureErr = fmt.Errorf("creating svc:docs: %w", tsservice.ErrNameTaken)
	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatal(err)
	}
	if got := f.m.Hosting("docs").Status; got != "name-taken" {
		t.Fatalf("ServiceStatus = %q, want name-taken", got)
	}

	f.defs.ensureErr = nil
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 100 {
			f.m.Hosting("docs")
			f.m.Hosting("docs")
		}
	}()
	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatalf("EnsureServer: %v", err)
	}
	<-done

	if got := f.m.Hosting("docs").Error; got != "" {
		t.Errorf("ServiceError = %q, want empty after the retry", got)
	}
	f.m.waitRefresh(t)
	f.m.Hosting("docs")
	f.m.waitRefresh(t)
	if got := f.m.Hosting("docs").Status; got != "approved" {
		t.Errorf("ServiceStatus = %q, want approved", got)
	}
	if n := countOf(f.ev.all(), "ensure docs"); n != 2 {
		t.Errorf("Ensure called %d times, want 2", n)
	}

	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatal(err)
	}
	if n := countOf(f.ev.all(), "ensure docs"); n != 2 {
		t.Errorf("Ensure called %d times after success, want still 2", n)
	}
}

func TestFlip_DropsApprovalCache(t *testing.T) {
	f := newServicesFixture(t, true, false)
	f.useNodeFake()
	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatal(err)
	}
	f.m.Hosting("docs")
	f.m.waitRefresh(t)

	setPublic(t, f.store, "docs", "d1", true)
	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatal(err)
	}

	f.m.approvalMu.Lock()
	_, ok := f.m.approvals["docs"]
	f.m.approvalMu.Unlock()
	if ok {
		t.Error("approval cache entry survived the flip to a node")
	}
}

func TestServiceSite_ControlPlaneName(t *testing.T) {
	f := newServicesFixture(t, true, false)
	f.m.controlHostname = "docs"

	if err := f.m.EnsureServer("docs"); err != nil {
		t.Fatalf("EnsureServer: %v", err)
	}

	if n := countOf(f.ev.all(), "ensure docs"); n != 0 {
		t.Errorf("Ensure called %d times, want 0", n)
	}
	want := "site docs has the control plane's name; rename the site or the control plane"
	if got := f.m.Hosting("docs").Error; got != want {
		t.Errorf("ServiceError = %q, want %q", got, want)
	}
	if got := f.m.Hosting("docs").Status; got != "error" {
		t.Errorf("ServiceStatus = %q, want error", got)
	}
	if exists(f.m.markerPath("docs")) {
		t.Error("marker written although no service was defined")
	}
}
