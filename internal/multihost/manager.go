package multihost

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"path/filepath"
	"sync"
	"time"

	"tspages/internal/auth"
	"tspages/internal/serve"
	"tspages/internal/storage"
	"tspages/internal/telemetry"
	"tspages/internal/tsadapter"
	"tspages/internal/tsservice"
	"tspages/internal/web"

	"tailscale.com/tsnet"
)

type siteServer struct {
	ts          *tsnet.Server
	httpSrv     *http.Server
	redirectSrv *http.Server // HTTP-to-HTTPS redirect on port 80; nil if it failed to listen
	handler     *serve.Handler
	closer      func() error // if set, used instead of default close logic
	isPublic    bool
	isService   bool           // served via ListenService on the control plane; ts is nil
	defErr      error          // last error from Definitions.Ensure; guarded by Manager.mu
	svcLns      []net.Listener // service listeners, closed in Close to un-advertise the service
}

func (ss *siteServer) Close() error {
	if ss.closer != nil {
		return ss.closer()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := ss.httpSrv.Shutdown(ctx); err != nil {
		slog.Warn("graceful shutdown failed", "component", "multihost", "err", err)
	}
	if ss.redirectSrv != nil {
		if err := ss.redirectSrv.Shutdown(ctx); err != nil {
			slog.Warn("graceful shutdown of redirect server failed", "component", "multihost", "err", err)
		}
	}
	for _, ln := range ss.svcLns {
		if err := ln.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			slog.Warn("closing service listener failed", "component", "multihost", "err", err)
		}
	}
	if ss.ts == nil {
		return nil
	}
	return ss.ts.Close()
}

// siteStarter creates and starts a site server. The default implementation
// creates a real tsnet.Server; tests can replace this to avoid network calls.
type siteStarter func(site string) (*siteServer, error)

// nodeStarter starts a site as a tsnet node of its own.
type nodeStarter func(site string, public bool) (*siteServer, error)

// BuildStack constructs the full HTTP handler for a site, including auth
// middleware, analytics recording, form submission handling, and rate limiting.
type BuildStack func(site string, handler *serve.Handler, whoIs auth.WhoIsClient, isPublic bool) http.Handler

// ManagerConfig holds configuration for creating a new Manager.
type ManagerConfig struct {
	Store      *storage.Store
	StateDir   string
	AuthKey    string
	Tags       []string
	DNSSuffix  string
	Defaults   storage.SiteConfig
	MaxSites   int
	BuildStack BuildStack

	Services        bool
	ControlHostname string // the control plane's hostname, which no service site may take
	Host            ServiceHost
	HostWhoIs       auth.WhoIsClient
	Definitions     tsservice.Definitions // nil without API access
	Devices         tsservice.Devices     // nil without API access
	APITimeout      time.Duration         // 0 means 15s
}

// Manager tracks per-site tsnet servers.
type Manager struct {
	store      *storage.Store
	stateDir   string
	authKey    string
	tags       []string
	dnsSuffix  string
	defaults   storage.SiteConfig
	maxSites   int
	buildStack BuildStack
	startSite  siteStarter
	startNode  nodeStarter

	services        bool
	controlHostname string
	host            ServiceHost
	hostWhoIs       auth.WhoIsClient
	definitions     tsservice.Definitions
	devices         tsservice.Devices
	apiTimeout      time.Duration

	now func() time.Time

	mu       sync.Mutex
	servers  map[string]*siteServer
	starting map[string]chan struct{} // closed when startup completes
	stopped  map[string]bool          // sites that StopServer found starting

	approvalMu sync.Mutex
	approvals  map[string]approvalEntry
	refreshing map[string]bool
}

func New(cfg ManagerConfig) *Manager {
	m := &Manager{
		store:      cfg.Store,
		stateDir:   cfg.StateDir,
		authKey:    cfg.AuthKey,
		tags:       cfg.Tags,
		dnsSuffix:  cfg.DNSSuffix,
		defaults:   cfg.Defaults,
		maxSites:   cfg.MaxSites,
		buildStack: cfg.BuildStack,
		servers:    make(map[string]*siteServer),
		starting:   make(map[string]chan struct{}),
		stopped:    make(map[string]bool),

		services:        cfg.Services,
		controlHostname: cfg.ControlHostname,
		host:            cfg.Host,
		hostWhoIs:       cfg.HostWhoIs,
		definitions:     cfg.Definitions,
		devices:         cfg.Devices,
		apiTimeout:      cfg.APITimeout,

		now:        time.Now,
		approvals:  make(map[string]approvalEntry),
		refreshing: make(map[string]bool),
	}
	if m.apiTimeout == 0 {
		m.apiTimeout = 15 * time.Second
	}
	m.startSite = m.defaultStartSite
	m.startNode = m.startNodeSite
	return m
}

// EnsureServer starts a tsnet server for the given site if one isn't already running.
// If the site's public status has changed since it was started, the old server
// is stopped and a new one is started with the correct listener type.
func (m *Manager) EnsureServer(site string) error {
	if err := m.checkNameFree(site); err != nil {
		return err
	}
	m.mu.Lock()

	// If another goroutine is already starting this site, wait for it, then
	// look at the site afresh: its config may have changed since that
	// goroutine read it.
	for {
		ch, ok := m.starting[site]
		if !ok {
			break
		}
		m.mu.Unlock()
		<-ch
		m.mu.Lock()
	}

	var old *siteServer
	if existing, ok := m.servers[site]; ok {
		merged, err := m.resolveConfig(site)
		if err != nil {
			m.mu.Unlock()
			return err
		}
		wantPublic := merged.Public != nil && *merged.Public
		if existing.isPublic == wantPublic && !existing.refused() {
			if existing.handler != nil {
				existing.handler.InvalidateConfig()
			}
			if !existing.isService || existing.defErr == nil {
				m.mu.Unlock()
				return nil
			}
			ch := make(chan struct{})
			m.starting[site] = ch
			m.mu.Unlock()

			defErr := m.ensureDefinition(site)

			m.mu.Lock()
			existing.defErr = defErr
			stopped := m.servers[site] != existing
			foreign := !stopped && errors.Is(defErr, tsservice.ErrForeign)
			if foreign {
				m.servers[site] = refusedService(defErr)
			}
			delete(m.starting, site)
			close(ch)
			m.mu.Unlock()
			// StopServer retired the site meanwhile and may have deleted the
			// definition before it was recreated here.
			if stopped {
				m.deleteDefinition(site)
			}
			// The service turned out to be someone else's: stop offering
			// to host it.
			if foreign {
				if err := existing.Close(); err != nil {
					slog.Warn("closing site failed", "component", "multihost", "site", site, "err", err)
				}
			}
			return nil
		}
		// Public status changed, or the site was refused its service: close
		// the old server, fall through to start a new one.
		old = existing
		delete(m.servers, site)
	} else if m.siteCount() >= m.maxSites {
		m.mu.Unlock()
		return fmt.Errorf("maximum site limit (%d) reached", m.maxSites)
	}

	// Mark this site as starting so concurrent callers wait.
	ch := make(chan struct{})
	m.starting[site] = ch
	m.mu.Unlock()

	// Retire the old server (if restarting) outside the lock.
	// The starting guard prevents concurrent starts for the same site.
	if old != nil {
		slog.Info("restarting site", "component", "multihost", "site", site)
		if err := m.retire(site, old); err != nil {
			slog.Warn("closing site failed", "component", "multihost", "site", site, "err", err)
		}
	}

	ss, err := m.startSite(site)

	m.mu.Lock()
	delete(m.starting, site)
	close(ch)
	stopped := m.stopped[site]
	delete(m.stopped, site)
	if err == nil && !stopped {
		m.servers[site] = ss
		telemetry.SetActiveSites(len(m.servers))
	}
	m.mu.Unlock()

	// StopServer found the site starting and left stopping it to this call.
	if stopped {
		if err == nil {
			if err := m.retire(site, ss); err != nil {
				slog.Warn("closing site failed", "component", "multihost", "site", site, "err", err)
			}
		} else if m.services && m.hasMarker(site) {
			m.deleteDefinition(site)
		}
	}
	return err
}

// siteCount returns the number of sites that are running or starting. A
// running site whose definition is retried is in both maps and counts once.
// The caller holds m.mu.
func (m *Manager) siteCount() int {
	n := len(m.servers)
	for site := range m.starting {
		if _, ok := m.servers[site]; !ok {
			n++
		}
	}
	return n
}

// resolveConfig returns the site's merged config. In services mode a failed
// read is an error: taking the site for private there would retire a public
// site's node and delete its device.
func (m *Manager) resolveConfig(site string) (storage.SiteConfig, error) {
	merged, err := m.store.ResolveConfig(site, m.defaults)
	if err != nil && m.services {
		return merged, fmt.Errorf("reading config of site %q: %w", site, err)
	}
	return merged, nil
}

// defaultStartSite serves private sites as services in services mode, and
// everything else as a tsnet node of its own.
func (m *Manager) defaultStartSite(site string) (*siteServer, error) {
	merged, err := m.resolveConfig(site)
	if err != nil {
		return nil, err
	}
	public := merged.Public != nil && *merged.Public
	if m.services && !public {
		return m.startServiceSite(site)
	}
	if m.services && m.hasMarker(site) {
		m.deleteDefinition(site)
		// The node would register under another name, such as docs-1.
		if m.hasMarker(site) {
			return nil, m.errServiceHoldsName(site)
		}
	}
	return m.startNode(site, public)
}

func (m *Manager) startNodeSite(site string, public bool) (*siteServer, error) {
	srv := &tsnet.Server{
		Hostname:      site,
		Dir:           filepath.Join(m.stateDir, "sites", site),
		AuthKey:       m.authKey,
		AdvertiseTags: m.tags,
		UserLogf:      func(format string, args ...any) { slog.Debug(fmt.Sprintf(format, args...), "component", "tsnet") },
	}

	lc, err := srv.LocalClient()
	if err != nil {
		srv.Close() //nolint:errcheck // cleanup on error path
		return nil, fmt.Errorf("local client for site %q: %w", site, err)
	}

	handler := serve.NewHandler(m.store, site, m.dnsSuffix, m.defaults)
	handler.SetPublic(public)

	h := m.buildStack(site, handler, tsadapter.New(lc), public)

	var ln net.Listener
	if public {
		ln, err = srv.ListenFunnel("tcp", ":443")
	} else {
		ln, err = srv.ListenTLS("tcp", ":443")
	}
	if err != nil {
		srv.Close() //nolint:errcheck // cleanup on error path
		return nil, fmt.Errorf("listen for site %q: %w", site, err)
	}

	httpSrv := web.NewServer(h)
	go func() {
		if public {
			slog.Info("site listening", "component", "multihost", "site", site, "url", "https://"+site, "public", true)
		} else {
			slog.Info("site listening", "component", "multihost", "site", site, "url", "https://"+site)
		}
		if err := httpSrv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			slog.Error("site serve error", "component", "multihost", "site", site, "err", err)
		}
	}()

	// Browsers try plain HTTP first when someone types a short name like
	// "docs/", so redirect port 80 to HTTPS on the full MagicDNS name.
	// This listener is tailnet-only, even for public sites.
	var redirectSrv *http.Server
	if httpLn, err := srv.Listen("tcp", ":80"); err != nil {
		slog.Warn("listening for HTTP redirects failed", "component", "multihost", "site", site, "err", err)
	} else {
		fqdn := ""
		if m.dnsSuffix != "" {
			fqdn = site + "." + m.dnsSuffix
		}
		redirectSrv = web.NewServer(web.HTTPSRedirect(fqdn))
		go func() {
			if err := redirectSrv.Serve(httpLn); !errors.Is(err, http.ErrServerClosed) {
				slog.Error("site redirect serve error", "component", "multihost", "site", site, "err", err)
			}
		}()
	}

	return &siteServer{ts: srv, httpSrv: httpSrv, redirectSrv: redirectSrv, handler: handler, isPublic: public}, nil
}

// StopServer shuts down and removes the tsnet server for the given site.
func (m *Manager) StopServer(site string) error {
	m.mu.Lock()
	ss, ok := m.servers[site]
	if !ok {
		_, starting := m.starting[site]
		if starting {
			m.stopped[site] = true
		}
		m.mu.Unlock()
		// A service site that failed to listen still has its definition.
		if m.services && !starting && m.hasMarker(site) {
			m.deleteDefinition(site)
		}
		return nil
	}
	delete(m.servers, site)
	telemetry.SetActiveSites(len(m.servers))
	m.mu.Unlock()

	slog.Info("stopping site", "component", "multihost", "site", site)
	return m.retire(site, ss)
}

// StartExistingSites starts servers for all created sites. In services mode
// it starts a few at a time, so one slow API call doesn't delay the others.
// Sites without an active deployment will serve a placeholder page.
func (m *Manager) StartExistingSites() error {
	sites, err := m.store.ListSites()
	if err != nil {
		return fmt.Errorf("listing sites: %w", err)
	}
	names := make([]string, 0, len(sites))
	for _, s := range sites {
		names = append(names, s.Name)
	}
	m.releaseServiceNames(names)
	limit := 1
	if m.services {
		limit = 4
	}
	sem := make(chan struct{}, limit)
	var wg sync.WaitGroup
	for _, s := range sites {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			if err := m.EnsureServer(s.Name); err != nil {
				slog.Warn("failed to start site", "component", "multihost", "site", s.Name, "err", err)
			}
		})
	}
	wg.Wait()
	return nil
}

// IsRunning reports whether a tsnet server is running for the given site.
func (m *Manager) IsRunning(site string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.servers[site]
	return ok
}

// RunningCount returns the number of currently running site servers.
func (m *Manager) RunningCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.servers)
}

// Close shuts down all site servers.
func (m *Manager) Close() {
	m.mu.Lock()
	snapshot := make(map[string]*siteServer, len(m.servers))
	maps.Copy(snapshot, m.servers)
	m.servers = make(map[string]*siteServer)
	m.mu.Unlock()

	for name, ss := range snapshot {
		slog.Info("stopping site", "component", "multihost", "site", name)
		if err := ss.Close(); err != nil {
			slog.Warn("closing site", "component", "multihost", "site", name, "err", err)
		}
	}
}
