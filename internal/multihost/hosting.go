package multihost

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"tspages/internal/tsservice"
)

const approvalCacheTTL = 30 * time.Second

type approvalEntry struct {
	status string
	at     time.Time
}

// Hosting reports how the site is hosted; see tsservice.Hosting. A site that
// isn't running reports "unknown". It never calls the API inline: approval is
// read from a cache that a background refresh keeps fresh, and is "unknown"
// until the first refresh completes.
func (m *Manager) Hosting(site string) tsservice.Hosting {
	if !m.services {
		return tsservice.Hosting{}
	}

	m.mu.Lock()
	ss, ok := m.servers[site]
	var defErr error
	if ok {
		defErr = ss.defErr
	}
	m.mu.Unlock()
	switch {
	case !ok:
		return tsservice.Hosting{Status: "unknown"}
	case !ss.isService:
		return tsservice.Hosting{Status: "node"}
	case errors.Is(defErr, tsservice.ErrNameTaken):
		return tsservice.Hosting{Status: "name-taken", Error: defErr.Error()}
	case defErr != nil:
		return tsservice.Hosting{Status: "error", Error: defErr.Error()}
	case m.definitions == nil:
		return tsservice.Hosting{Status: "unknown"}
	}

	m.approvalMu.Lock()
	defer m.approvalMu.Unlock()
	cached, ok := m.approvals[site]
	if (!ok || m.now().Sub(cached.at) >= approvalCacheTTL) && !m.refreshing[site] {
		m.refreshing[site] = true
		go m.refreshApproval(site)
	}
	if ok {
		return tsservice.Hosting{Status: cached.status}
	}
	return tsservice.Hosting{Status: "unknown"}
}

func (m *Manager) refreshApproval(site string) {
	status, err := m.lookupApproval(site)

	m.mu.Lock()
	ss, running := m.servers[site]
	if running && ss.defErr == nil && errors.Is(err, tsservice.ErrNotDefined) {
		// As a definition error, it makes the next EnsureServer define the
		// service again.
		ss.defErr = fmt.Errorf("%w; it is created again on the site's next deploy or config change", err)
	}
	m.mu.Unlock()

	m.approvalMu.Lock()
	defer m.approvalMu.Unlock()
	delete(m.refreshing, site)
	if running {
		m.approvals[site] = approvalEntry{status: status, at: m.now()}
	}
}

func (m *Manager) lookupApproval(site string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), m.apiTimeout)
	defer cancel()
	nodeID, err := m.host.NodeID(ctx)
	if err != nil {
		slog.Warn("reading host node ID failed", "component", "multihost", "site", site, "err", err)
		return "unknown", err
	}
	approval, err := m.definitions.Approval(ctx, site, nodeID)
	if err != nil {
		slog.Warn("reading service approval failed", "component", "multihost", "site", site, "err", err)
		return "unknown", err
	}
	return string(approval), nil
}
