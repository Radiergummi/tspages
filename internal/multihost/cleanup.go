package multihost

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// ErrServiceHoldsName means a service defined while services mode was on still
// holds the site's name, so a node would come up under a different name.
var ErrServiceHoldsName = errors.New("a tspages service holds the site's name")

func (m *Manager) nodeDir(site string) string {
	return filepath.Join(m.stateDir, "sites", site)
}

// writeNodeID records the site node's ID, so the device can be deleted when
// the site becomes a service.
func (m *Manager) writeNodeID(site, id string) {
	if err := os.WriteFile(filepath.Join(m.nodeDir(site), "node-id"), []byte(id), 0o600); err != nil {
		slog.Warn("recording node ID failed", "component", "multihost", "site", site, "err", err)
	}
}

// removeOldDevice deletes the device of the site's former node and its state
// directory, freeing the name for svc:<site>. Only the device recorded in
// node-id, or else the one named <site>.<suffix> tagged only with the
// configured tags, is deleted.
func (m *Manager) removeOldDevice(ctx context.Context, site string) error {
	dir := m.nodeDir(site)
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	name := site + "." + m.dnsSuffix
	if m.devices == nil {
		return fmt.Errorf("device %s may still hold the name; delete it in the admin console", name)
	}

	data, err := os.ReadFile(filepath.Join(dir, "node-id"))
	id := strings.TrimSpace(string(data))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("reading node ID of %s: %w", name, err)
	}
	if id == "" {
		var found bool
		id, found, err = m.devices.Find(ctx, name, m.tags)
		if err != nil {
			return fmt.Errorf("finding device %s: %w", name, err)
		}
		if !found {
			slog.Warn("no device tagged only with tspages' tags found; not deleting any",
				"component", "multihost", "site", site, "device", name, "tags", m.tags)
		}
	}
	if id != "" {
		if err := m.devices.Delete(ctx, id); err != nil {
			return fmt.Errorf("deleting device %s (%s); delete it in the admin console: %w", name, id, err)
		}
		slog.Info("deleted old site device", "component", "multihost", "site", site, "device", name, "node", id)
	}
	return os.RemoveAll(dir)
}

func (m *Manager) markerPath(site string) string {
	return filepath.Join(m.stateDir, "services", site)
}

// markService records that svc:<site> was defined by tspages.
func (m *Manager) markService(site string) error {
	if err := os.MkdirAll(filepath.Dir(m.markerPath(site)), 0o700); err != nil {
		return err
	}
	return os.WriteFile(m.markerPath(site), nil, 0o600)
}

func (m *Manager) unmarkService(site string) error {
	if err := os.Remove(m.markerPath(site)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// markedServices returns the sites with a service marker.
func (m *Manager) markedServices() ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(m.stateDir, "services"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sites := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			sites = append(sites, e.Name())
		}
	}
	return sites, nil
}

// deleteDefinition removes svc:<site> and its marker. Failure is logged; the
// marker stays so the definition can be found again.
func (m *Manager) deleteDefinition(site string) {
	if m.definitions == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), m.apiTimeout)
	defer cancel()
	if err := m.definitions.Delete(ctx, site); err != nil {
		slog.Warn("deleting service definition failed; delete it in the admin console",
			"component", "multihost", "site", site, "service", "svc:"+site, "err", err)
		return
	}
	if err := m.unmarkService(site); err != nil {
		slog.Warn("removing service marker failed", "component", "multihost", "site", site, "err", err)
	}
}

// retire closes a server that stops serving its site: before the site
// restarts as the other kind, or when the site limit refuses it. A service's definition is deleted once its listeners are closed; a node's
// device is deleted by startServiceSite.
func (m *Manager) retire(site string, old *siteServer) {
	if err := old.Close(); err != nil {
		slog.Warn("closing site failed", "component", "multihost", "site", site, "err", err)
	}
	if old.isService {
		m.deleteDefinition(site)
	}
}

// releaseServiceNames deletes the definitions of sites that were served as
// services, when services mode is off. Sites whose definition remains keep
// their marker and are refused by EnsureServer.
func (m *Manager) releaseServiceNames() {
	if m.services || m.definitions == nil {
		return
	}
	sites, err := m.markedServices()
	if err != nil {
		slog.Warn("reading service markers failed", "component", "multihost", "err", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), m.apiTimeout)
	managed, err := m.definitions.ListManaged(ctx)
	cancel()
	if err != nil {
		slog.Warn("listing service definitions failed", "component", "multihost", "err", err)
	}
	for _, site := range slices.Compact(slices.Sorted(slices.Values(append(sites, managed...)))) {
		m.deleteDefinition(site)
	}
}

// checkNameFree fails when services mode is off but a service still holds the
// site's name.
func (m *Manager) checkNameFree(site string) error {
	if m.services {
		return nil
	}
	if _, err := os.Stat(m.markerPath(site)); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return fmt.Errorf("svc:%s still holds the site's name; delete it in the Tailscale admin console, then remove %s: %w",
		site, m.markerPath(site), ErrServiceHoldsName)
}
