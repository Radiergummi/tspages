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
// mode is off. A site that isn't running reports "unknown".
func (m *Manager) ServiceStatus(site string) string {
	if !m.services {
		return ""
	}

	m.mu.Lock()
	ss, ok := m.servers[site]
	m.mu.Unlock()
	switch {
	case !ok:
		return "unknown"
	case !ss.isService:
		return "node"
	case errors.Is(ss.defErr, tsservice.ErrNameTaken):
		return "name-taken"
	case ss.defErr != nil:
		return "error"
	case m.definitions == nil:
		return "unknown"
	}

	m.approvalMu.Lock()
	cached, ok := m.approvals[site]
	m.approvalMu.Unlock()
	if ok && m.now().Sub(cached.at) < approvalCacheTTL {
		return cached.status
	}

	status := m.lookupApproval(site)
	m.approvalMu.Lock()
	m.approvals[site] = approvalEntry{status: status, at: m.now()}
	m.approvalMu.Unlock()
	return status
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
