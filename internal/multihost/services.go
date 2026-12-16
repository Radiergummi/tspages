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

// startServiceSite serves a private site as svc:<site> on the control plane.
// A failed definition is recorded; the site listens anyway, so it serves as
// soon as the definition is fixed. It listens before defining the service,
// because defining it deletes the site's old device: a host that can't
// serve the site must leave that device alone.
func (m *Manager) startServiceSite(site string) (*siteServer, error) {
	ln, fqdn, err := m.host.ListenService(site, 443, true)
	if err != nil {
		return nil, fmt.Errorf("listen for service site %q: %w", site, err)
	}

	defErr := m.ensureDefinition(site)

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

	return &siteServer{httpSrv: httpSrv, redirectSrv: redirectSrv, handler: handler, isService: true, defErr: defErr, svcLns: svcLns}, nil
}

// ensureDefinition deletes the device of the site's former node, which holds
// the name, then creates svc:<site>. Failures are logged and returned.
func (m *Manager) ensureDefinition(site string) error {
	if strings.EqualFold(site, m.controlHostname) {
		err := fmt.Errorf("site %s has the control plane's name; rename the site or the control plane", site)
		slog.Warn("not defining service", "component", "multihost", "site", site, "err", err)
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), m.apiTimeout)
	rmErr := m.removeOldDevice(ctx, site)
	cancel()
	if rmErr != nil {
		slog.Warn("removing old site device failed", "component", "multihost", "site", site, "err", rmErr)
	}
	if err := m.markService(site); err != nil {
		slog.Warn("writing service marker failed", "component", "multihost", "site", site, "err", err)
	}
	if m.definitions == nil {
		return nil
	}

	ctx, cancel = context.WithTimeout(context.Background(), m.apiTimeout)
	defErr := m.definitions.Ensure(ctx, site)
	cancel()
	if defErr != nil {
		slog.Warn("ensuring service definition failed", "component", "multihost", "site", site, "err", defErr)
		if rmErr != nil {
			defErr = errors.Join(defErr, rmErr)
		}
	}
	return defErr
}
