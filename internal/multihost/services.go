package multihost

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"

	"tspages/internal/serve"
	"tspages/internal/tsservice"
	"tspages/internal/web"

	"tailscale.com/client/local"
	"tailscale.com/tsnet"
)

// ServiceHost listens for Tailscale Services on the control plane's node.
type ServiceHost interface {
	// ListenService listens on port of svc:<site> and returns the listener
	// and the service's FQDN.
	ListenService(site string, port uint16, terminateTLS bool) (net.Listener, string, error)
	// NodeID returns the host node's stable ID.
	NodeID(ctx context.Context) (string, error)
}

type tsnetHost struct {
	lc *local.Client

	nodeMu sync.Mutex
	nodeID string // cached once known; a node's stable ID never changes

	// mu serialises listen and close: tsnet reads and writes the serve
	// config without a lock, so concurrent calls fail with ErrETagMismatch.
	mu     sync.Mutex
	listen func(site string, port uint16, terminateTLS bool) (net.Listener, string, error)
}

// NewTSNetHost returns a ServiceHost backed by the control plane's tsnet
// server. Service connections arrive from a local address; WhoIs on the
// control plane still resolves the visitor because tsnet registers each
// proxied connection with RegisterIPPortIdentity (ipn/ipnlocal/serve.go).
// CLAUDE.md lists the check to repeat on every tailscale.com upgrade.
func NewTSNetHost(srv *tsnet.Server, lc *local.Client) ServiceHost {
	return &tsnetHost{
		lc: lc,
		listen: func(site string, port uint16, terminateTLS bool) (net.Listener, string, error) {
			ln, err := srv.ListenService(tsservice.ServiceName(site), tsnet.ServiceModeTCP{Port: port, TerminateTLS: terminateTLS})
			if err != nil {
				return nil, "", err
			}
			return ln, ln.FQDN, nil
		},
	}
}

func (h *tsnetHost) ListenService(site string, port uint16, terminateTLS bool) (net.Listener, string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	ln, fqdn, err := h.listen(site, port, terminateTLS)
	if err != nil {
		return nil, "", err
	}
	return &lockedListener{Listener: ln, mu: &h.mu}, fqdn, nil
}

// lockedListener closes under the host's lock, since closing a service
// listener rewrites the serve config too.
type lockedListener struct {
	net.Listener
	mu *sync.Mutex
}

func (l *lockedListener) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.Listener.Close()
}

func (h *tsnetHost) NodeID(ctx context.Context) (string, error) {
	h.nodeMu.Lock()
	defer h.nodeMu.Unlock()
	if h.nodeID != "" {
		return h.nodeID, nil
	}
	st, err := h.lc.StatusWithoutPeers(ctx)
	if err != nil {
		return "", err
	}
	if st.Self == nil || st.Self.ID == "" {
		return "", errors.New("status has no self node")
	}
	h.nodeID = string(st.Self.ID)
	return h.nodeID, nil
}

// refusedService is a service site that doesn't listen, because svc:<site>
// isn't this instance's to host. It keeps the reason for Hosting; the next
// EnsureServer starts the site again.
func refusedService(err error) *siteServer {
	return &siteServer{isService: true, defErr: err, closer: func() error { return nil }}
}

// refused reports whether ss came from refusedService.
func (ss *siteServer) refused() bool {
	return ss.isService && len(ss.svcLns) == 0
}

// startServiceSite serves a private site as svc:<site> on the control plane.
// A failed definition is recorded; the site listens anyway, so it serves as
// soon as the definition is fixed, unless the service is someone else's.
//
// A site this instance hasn't served as a service before asks the API first,
// so it never advertises a service it doesn't own. A site with a marker
// listens first, so it is reachable while the API answers. Either way the
// site's old device is only deleted once the site listens: a host that can't
// serve the site must leave that device alone.
func (m *Manager) startServiceSite(site string) (*siteServer, error) {
	if strings.EqualFold(site, m.controlHostname) {
		err := fmt.Errorf("site %s has the control plane's name; rename the site or the control plane", site)
		slog.Warn("not defining service", "component", "multihost", "site", site, "err", err)
		return refusedService(err), nil
	}

	askFirst := m.definitions != nil && !m.hasMarker(site)
	var defErr error
	if askFirst {
		if defErr = m.defineService(site); errors.Is(defErr, tsservice.ErrForeign) {
			return refusedService(defErr), nil
		}
	}

	ln, fqdn, err := m.host.ListenService(site, 443, true)
	if err != nil {
		if askFirst {
			m.deleteDefinition(site)
		}
		return nil, fmt.Errorf("listen for service site %q: %w", site, err)
	}

	handler := serve.NewHandler(m.store, site, m.dnsSuffix, m.defaults)
	handler.SetPublic(false)

	httpSrv := web.NewServer(m.buildStack(site, handler, m.hostWhoIs, false))
	go func() {
		slog.Info("site listening", "component", "multihost", "site", site, "url", "https://"+fqdn, "service", true)
		if err := httpSrv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			slog.Error("site serve error", "component", "multihost", "site", site, "err", err)
		}
	}()

	svcLns := []net.Listener{ln}
	var redirectSrv *http.Server
	if httpLn, _, err := m.host.ListenService(site, 80, false); err != nil {
		slog.Warn("listening for HTTP redirects failed", "component", "multihost", "site", site, "err", err)
	} else {
		svcLns = append(svcLns, httpLn)
		redirectSrv = web.NewServer(web.HTTPSRedirect(fqdn))
		go func() {
			if err := redirectSrv.Serve(httpLn); !errors.Is(err, http.ErrServerClosed) {
				slog.Error("site redirect serve error", "component", "multihost", "site", site, "err", err)
			}
		}()
	}
	ss := &siteServer{httpSrv: httpSrv, redirectSrv: redirectSrv, handler: handler, isService: true, svcLns: svcLns}

	if !askFirst {
		defErr = m.defineService(site)
	}
	ss.defErr = m.settleOldDevice(site, defErr)
	if errors.Is(ss.defErr, tsservice.ErrForeign) {
		if err := ss.Close(); err != nil {
			slog.Warn("closing site failed", "component", "multihost", "site", site, "err", err)
		}
		return refusedService(ss.defErr), nil
	}
	return ss, nil
}

// ensureDefinition creates svc:<site> and deals with the device of the site's
// former node. Failures are logged and returned.
func (m *Manager) ensureDefinition(site string) error {
	return m.settleOldDevice(site, m.defineService(site))
}

// defineService creates svc:<site> and leaves a marker saying it may exist.
// A service someone else defined gets no marker.
func (m *Manager) defineService(site string) error {
	if err := m.markService(site); err != nil {
		slog.Warn("writing service marker failed", "component", "multihost", "site", site, "err", err)
	}
	if m.definitions == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), m.apiTimeout)
	defer cancel()
	err := m.definitions.Ensure(ctx, site)
	if err != nil {
		slog.Warn("ensuring service definition failed", "component", "multihost", "site", site, "err", err)
	}
	if errors.Is(err, tsservice.ErrForeign) {
		if err := m.unmarkService(site); err != nil {
			slog.Warn("removing service marker failed", "component", "multihost", "site", site, "err", err)
		}
	}
	return err
}

// settleOldDevice deletes the device of the site's former node once the
// service is defined, or when that device holds the name the service needs;
// then the service is defined again. It returns the definition's final
// error. Any other definition error leaves the device alone, since without
// a service the site may have to go back to it.
func (m *Manager) settleOldDevice(site string, defErr error) error {
	if defErr != nil && !errors.Is(defErr, tsservice.ErrNameTaken) {
		return defErr
	}
	ctx, cancel := context.WithTimeout(context.Background(), m.apiTimeout)
	removed, rmErr := m.removeOldDevice(ctx, site)
	cancel()
	if rmErr != nil {
		slog.Warn("removing old site device failed", "component", "multihost", "site", site, "err", rmErr)
	}
	switch {
	case defErr == nil:
		return nil
	case removed:
		return m.defineService(site)
	case rmErr != nil:
		return errors.Join(defErr, rmErr)
	}
	return defErr
}
