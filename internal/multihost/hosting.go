package multihost

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"tspages/internal/tsservice"
)

const approvalCacheTTL = 30 * time.Second

type approvalEntry struct {
	status string
	at     time.Time
}

// ServiceStatus reports how the site is hosted: "node", "approved",
// "pending", "name-taken", "error" or "unknown". It is empty when services
// mode is off. A site that isn't running reports "unknown". It never calls
// the API inline: approval is read from a cache that a background refresh
// keeps fresh, and is "unknown" until the first refresh completes.
func (m *Manager) ServiceStatus(site string) string {
	if !m.services {
		return ""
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
		return "unknown"
	case !ss.isService:
		return "node"
	case errors.Is(defErr, tsservice.ErrNameTaken):
		return "name-taken"
	case defErr != nil:
		return "error"
	case m.definitions == nil:
		return "unknown"
	}

	m.approvalMu.Lock()
	defer m.approvalMu.Unlock()
	cached, ok := m.approvals[site]
	if (!ok || m.now().Sub(cached.at) >= approvalCacheTTL) && !m.refreshing[site] {
		m.refreshing[site] = true
		go m.refreshApproval(site)
	}
	if ok {
		return cached.status
	}
	return "unknown"
}

// ServiceError returns the last error from creating the site's service
// definition, or "" when there is none.
func (m *Manager) ServiceError(site string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ss, ok := m.servers[site]; ok && ss.isService && ss.defErr != nil {
		return ss.defErr.Error()
	}
	return ""
}

func (m *Manager) refreshApproval(site string) {
	status := m.lookupApproval(site)

	m.mu.Lock()
	_, running := m.servers[site]
	m.mu.Unlock()

	m.approvalMu.Lock()
	defer m.approvalMu.Unlock()
	delete(m.refreshing, site)
	if running {
		m.approvals[site] = approvalEntry{status: status, at: m.now()}
	}
}

func (m *Manager) lookupApproval(site string) string {
	ctx, cancel := context.WithTimeout(context.Background(), m.apiTimeout)
	defer cancel()
	nodeID, err := m.host.NodeID(ctx)
	if err != nil {
		slog.Warn("reading host node ID failed", "component", "multihost", "site", site, "err", err)
		return "unknown"
	}
	approval, err := m.definitions.Approval(ctx, site, nodeID)
	if err != nil {
		slog.Warn("reading service approval failed", "component", "multihost", "site", site, "err", err)
		return "unknown"
	}
	switch approval {
	case tsservice.Approved:
		return "approved"
	case tsservice.Pending:
		return "pending"
	}
	return "unknown"
}
