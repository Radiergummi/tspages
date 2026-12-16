package multihost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"

	"tspages/internal/tsservice"

	"tailscale.com/ipn"
)

// ErrServiceHoldsName means a service defined while services mode was on still
// holds the site's name, so a node would come up under a different name.
var ErrServiceHoldsName = errors.New("a tspages service holds the site's name")

func (m *Manager) nodeDir(site string) string {
	return filepath.Join(m.stateDir, "sites", site)
}

// siteNodeID returns the StableNodeID that the site's tsnet state in dir is
// logged in as, or "" when it never logged in. The state is tsnet's FileStore:
// a JSON map of state keys whose _profiles entry holds the login profiles and
// whose _current-profile entry names the current one by key.
func siteNodeID(dir string) (string, error) {
	data, err := os.ReadFile(filepath.Join(dir, "tailscaled.state"))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var state map[ipn.StateKey][]byte
	if err := json.Unmarshal(data, &state); err != nil {
		return "", err
	}
	var profiles map[ipn.ProfileID]ipn.LoginProfile
	if b := state[ipn.KnownProfilesStateKey]; len(b) > 0 {
		if err := json.Unmarshal(b, &profiles); err != nil {
			return "", err
		}
	}
	current := ipn.StateKey(state[ipn.CurrentProfileStateKey])
	for _, p := range profiles {
		if len(profiles) == 1 || p.Key == current {
			return string(p.NodeID), nil
		}
	}
	return "", nil
}

// removeOldDevice deletes the device of the site's former node and its state
// directory, freeing the name for svc:<site>. The device is identified only by
// the node ID in the site's own tsnet state; without one, no device exists.
// The state directory stays when the device can't be deleted, since it holds
// the only record of the device's ID.
func (m *Manager) removeOldDevice(ctx context.Context, site string) error {
	dir := m.nodeDir(site)
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	name := site + "." + m.dnsSuffix
	id, err := siteNodeID(dir)
	if err != nil {
		return fmt.Errorf("reading node ID of %s from %s: %w", name, dir, err)
	}
	if id == "" {
		return os.RemoveAll(dir)
	}
	if m.devices == nil {
		return fmt.Errorf("device %s (%s) may still hold the name; delete it in the admin console", name, id)
	}
	hostID, err := m.host.NodeID(ctx)
	if err != nil {
		return fmt.Errorf("reading the control plane's node ID: %w", err)
	}
	if id == hostID {
		slog.Warn("site state holds the control plane's node ID; not deleting it",
			"component", "multihost", "site", site, "node", id, "dir", dir)
		return nil
	}
	if err := m.devices.Delete(ctx, id); err != nil {
		return fmt.Errorf("deleting device %s (%s); delete it in the admin console: %w", name, id, err)
	}
	slog.Info("deleted old site device", "component", "multihost", "site", site, "device", name, "node", id)
	return os.RemoveAll(dir)
}

func (m *Manager) markerPath(site string) string {
	return filepath.Join(m.stateDir, "services", site)
}

// hasMarker reports whether svc:<site> may have been defined by tspages.
func (m *Manager) hasMarker(site string) bool {
	_, err := os.Stat(m.markerPath(site))
	return !errors.Is(err, os.ErrNotExist)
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
	err := m.definitions.Delete(ctx, site)
	if errors.Is(err, tsservice.ErrForeign) {
		slog.Info("leaving service this instance didn't create", "component", "multihost", "site", site, "err", err)
		err = nil
	}
	if err != nil {
		slog.Warn("deleting service definition failed; delete it in the admin console",
			"component", "multihost", "site", site, "service", tsservice.ServiceName(site), "err", err)
		return
	}
	if err := m.unmarkService(site); err != nil {
		slog.Warn("removing service marker failed", "component", "multihost", "site", site, "err", err)
	}
}

// retire closes a server that stops serving its site, because the site is
// deleted or restarts as the other kind, and returns the close error. A
// service's definition is deleted once its listeners are closed; a node's
// device is deleted by ensureDefinition when the site starts as a service.
func (m *Manager) retire(site string, old *siteServer) error {
	m.approvalMu.Lock()
	delete(m.approvals, site)
	m.approvalMu.Unlock()
	err := old.Close()
	if old.isService {
		m.deleteDefinition(site)
	}
	return err
}

// releaseServiceNames deletes the definitions of sites that were served as
// services, when services mode is off. Sites whose definition remains keep
// their marker and are refused by EnsureServer. Managed definitions count
// only for the given local sites, so another tspages instance's services in
// the same tailnet are left alone.
func (m *Manager) releaseServiceNames(local []string) {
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
		level := slog.LevelWarn
		if len(sites) == 0 && errors.Is(err, tsservice.ErrMissingScope) {
			level = slog.LevelDebug
		}
		slog.Log(context.Background(), level, "listing service definitions failed", "component", "multihost", "err", err)
	}
	managed = slices.DeleteFunc(managed, func(site string) bool { return !slices.Contains(local, site) })
	for _, site := range slices.Compact(slices.Sorted(slices.Values(slices.Concat(sites, managed)))) {
		m.deleteDefinition(site)
	}
}

// checkNameFree fails when services mode is off but a service still holds the
// site's name.
func (m *Manager) checkNameFree(site string) error {
	if m.services {
		return nil
	}
	if !m.hasMarker(site) {
		return nil
	}
	return fmt.Errorf("svc:%s still holds the site's name; delete it in the Tailscale admin console, then remove %s: %w",
		site, m.markerPath(site), ErrServiceHoldsName)
}
