// Package tsservice manages Tailscale Service definitions and the devices
// behind them through the Tailscale API.
package tsservice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"
	tailscale "tailscale.com/client/tailscale/v2"
)

// ManagedComment marks the service definitions that one tspages instance
// created. Only those are updated or deleted by it. The instance is its
// control plane: hostname is for the reader, and nodeID, the control plane's
// stable node ID, tells apart instances configured with the same hostname.
func ManagedComment(hostname, nodeID string) string {
	return "managed-by: tspages (" + strings.ToLower(hostname) + ", " + nodeID + ")"
}

// tokenTimeout bounds OAuth token requests, which oauth2 otherwise sends
// without a timeout.
var tokenTimeout = 15 * time.Second

// OAuthClientSecretPrefix is the prefix of Tailscale OAuth client secrets.
// tsnet natively resolves auth keys with this prefix by exchanging the
// secret for a short-lived API token and minting a per-registration key.
const OAuthClientSecretPrefix = "tskey-client-" //nolint:gosec // G101: key-type prefix, not a credential

var (
	// ErrNameTaken is returned when a device already holds the service name.
	ErrNameTaken = errors.New("name held by a device")
	// ErrMissingScope is returned when the OAuth client lacks a needed scope.
	ErrMissingScope = errors.New("OAuth client lacks scope")
	// ErrForeign is returned when svc:<site> exists but this instance
	// didn't create it.
	ErrForeign = errors.New("service not created by this tspages instance")
	// ErrNotDefined is returned when svc:<site> doesn't exist.
	ErrNotDefined = errors.New("service is not defined")
)

// Hosting is how a site is served in services mode. Status is "node",
// "approved", "pending", "name-taken", "error" or "unknown", and empty when
// services mode is off. Error is the last error from defining the service.
type Hosting struct {
	Status string
	Error  string
}

// Approval is a host's approval state for a service.
type Approval string

const (
	Approved Approval = "approved"
	Pending  Approval = "pending"
	Unknown  Approval = "unknown"
)

// Definitions manages service definitions (the "services" scope).
type Definitions interface {
	// Ensure creates svc:<site>, or updates it if this instance created it
	// and its ports or tags differ.
	// Errors wrap ErrNameTaken, ErrMissingScope or ErrForeign.
	Ensure(ctx context.Context, site string) error
	// Delete removes svc:<site> if this instance created it, and otherwise
	// fails with ErrForeign. A 404 is confirmed with a list call, since the
	// API also answers 404 when the services scope is missing.
	Delete(ctx context.Context, site string) error
	// ListManaged returns the sites whose definition carries this
	// instance's ManagedComment.
	ListManaged(ctx context.Context) ([]string, error)
	// Approval reports whether hostNodeID is approved to host svc:<site>,
	// and fails with ErrNotDefined when the service doesn't exist.
	Approval(ctx context.Context, site, hostNodeID string) (Approval, error)
}

// Devices manages tailnet devices (the "devices:core" scope).
type Devices interface {
	// Delete removes a device; a missing device is not an error. A 404 is
	// confirmed with a list call, like Definitions.Delete.
	Delete(ctx context.Context, nodeID string) error
}

type definitions struct {
	client  *tailscale.Client
	baseURL string
	tags    []string
	comment string       // ManagedComment of this instance
	http    *http.Client // services-scoped, for endpoints the client lacks
}

type devices struct {
	client *tailscale.Client
}

// NewAPI returns nil, nil when authKey isn't an OAuth client secret.
// hostname and nodeID are the control plane's, which identify this tspages
// instance's service definitions; see ManagedComment.
func NewAPI(authKey string, tags []string, hostname, nodeID string) (Definitions, Devices) {
	if !strings.HasPrefix(authKey, OAuthClientSecretPrefix) {
		return nil, nil
	}
	secret, query, _ := strings.Cut(authKey, "?")
	params, _ := url.ParseQuery(query)
	baseURL := strings.TrimSuffix(params.Get("baseURL"), "/")
	if baseURL == "" {
		baseURL = "https://api.tailscale.com"
	}
	base, err := url.Parse(baseURL)
	if err != nil {
		return nil, nil
	}

	client := func(scope string) *tailscale.Client {
		return &tailscale.Client{BaseURL: base, Auth: newOAuth(baseURL, secret, scope)}
	}
	defs := &definitions{client: client("services"), baseURL: baseURL, tags: tags, comment: ManagedComment(hostname, nodeID)}
	defs.http = defs.client.Auth.HTTPClient(&http.Client{}, baseURL)
	return defs, &devices{client: client("devices:core")}
}

// oauth authenticates with one token source, so every client built from it
// shares one token.
type oauth struct {
	source oauth2.TokenSource
}

func newOAuth(baseURL, secret, scope string) *oauth {
	cfg := clientcredentials.Config{
		ClientID:     "tspages",
		ClientSecret: secret,
		TokenURL:     baseURL + "/api/v2/oauth/token",
		Scopes:       []string{scope},
	}
	ctx := context.WithValue(context.Background(), oauth2.HTTPClient, &http.Client{Timeout: tokenTimeout})
	return &oauth{source: cfg.TokenSource(ctx)}
}

func (o *oauth) HTTPClient(orig *http.Client, _ string) *http.Client {
	return &http.Client{
		Transport:     &oauth2.Transport{Base: orig.Transport, Source: o.source},
		CheckRedirect: orig.CheckRedirect,
		Jar:           orig.Jar,
		Timeout:       orig.Timeout,
	}
}

// ServiceName returns the Tailscale Service name of a site.
func ServiceName(site string) string { return "svc:" + site }

func status(err error) int {
	var apiErr tailscale.APIError
	if errors.As(err, &apiErr) {
		return apiErr.Status
	}
	return 0
}

// lookup returns svc:<site>, or nil when it doesn't exist, and fails with
// ErrForeign when it exists without this instance's comment. A 404 counts as
// missing; the caller's next call tells a missing service from a missing
// scope. So does a 400, which the API answers while a device holds the name
// ("name exists but is not a service"); creating the service then answers 409.
func (a *definitions) lookup(ctx context.Context, site string) (*tailscale.Service, error) {
	svc, err := a.client.Services().Get(ctx, ServiceName(site))
	switch {
	case status(err) == http.StatusNotFound, status(err) == http.StatusBadRequest:
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("reading %s: %w", ServiceName(site), err)
	case svc.Comment != a.comment:
		return nil, fmt.Errorf("%s: %w (its comment is %q, not %q); delete it in the admin console or rename the site",
			ServiceName(site), ErrForeign, svc.Comment, a.comment)
	}
	return svc, nil
}

// sameSet reports whether a and b hold the same strings in any order.
func sameSet(a, b []string) bool {
	a, b = slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b))
	return slices.Equal(a, b)
}

func (a *definitions) Ensure(ctx context.Context, site string) error {
	existing, err := a.lookup(ctx, site)
	if err != nil {
		return err
	}
	svc := tailscale.Service{
		Name:    ServiceName(site),
		Ports:   []string{"tcp:443", "tcp:80"},
		Tags:    a.tags,
		Comment: a.comment,
	}
	if existing != nil {
		if sameSet(existing.Ports, svc.Ports) && sameSet(existing.Tags, svc.Tags) {
			return nil
		}
		// An update replaces the whole service, so it carries the
		// addresses the service already has, as Tailscale's operator does.
		svc.Addrs = existing.Addrs
	}
	err = a.client.Services().CreateOrUpdate(ctx, svc)
	switch status(err) {
	case http.StatusConflict:
		return fmt.Errorf("creating %s: %w: %w", ServiceName(site), ErrNameTaken, err)
	case http.StatusNotFound:
		return fmt.Errorf("creating %s: %w \"services\": %w", ServiceName(site), ErrMissingScope, err)
	}
	return err
}

func (a *definitions) Delete(ctx context.Context, site string) error {
	existing, err := a.lookup(ctx, site)
	if err != nil {
		return err
	}
	if existing != nil {
		err = a.client.Services().Delete(ctx, ServiceName(site))
	}
	if existing == nil || status(err) == http.StatusNotFound {
		_, err = a.listServices(ctx)
	}
	return err
}

func (a *definitions) listServices(ctx context.Context) ([]tailscale.Service, error) {
	svcs, err := a.client.Services().List(ctx)
	if status(err) == http.StatusNotFound {
		return nil, fmt.Errorf("listing services: %w \"services\": %w", ErrMissingScope, err)
	}
	return svcs, err
}

func (a *definitions) ListManaged(ctx context.Context) ([]string, error) {
	svcs, err := a.listServices(ctx)
	if err != nil {
		return nil, err
	}
	var sites []string
	for _, svc := range svcs {
		if svc.Comment == a.comment {
			sites = append(sites, strings.TrimPrefix(svc.Name, ServiceName("")))
		}
	}
	return sites, nil
}

func (a *definitions) Approval(ctx context.Context, site, hostNodeID string) (Approval, error) {
	u := a.baseURL + "/api/v2/tailnet/-/vip-services/" + url.PathEscape(ServiceName(site)) + "/devices"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return Unknown, err
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return Unknown, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		// The API answers 404 for a missing service and for a missing
		// scope alike; the list tells them apart.
		if _, err := a.listServices(ctx); err != nil {
			return Unknown, fmt.Errorf("reading approval of %s: %w", ServiceName(site), err)
		}
		return Unknown, fmt.Errorf("reading approval of %s: %w", ServiceName(site), ErrNotDefined)
	}
	if resp.StatusCode != http.StatusOK {
		return Unknown, fmt.Errorf("reading approval of %s: unexpected status %s", ServiceName(site), resp.Status)
	}
	var body struct {
		Hosts []struct {
			NodeID        string `json:"nodeId"`
			ApprovalLevel string `json:"approvalLevel"`
		} `json:"hosts"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return Unknown, fmt.Errorf("decoding approval of %s: %w", ServiceName(site), err)
	}
	for _, h := range body.Hosts {
		if h.NodeID == hostNodeID && strings.HasPrefix(h.ApprovalLevel, "approved") {
			return Approved, nil
		}
	}
	return Pending, nil
}

func (a *devices) Delete(ctx context.Context, nodeID string) error {
	err := a.client.Devices().Delete(ctx, nodeID)
	if status(err) == http.StatusNotFound {
		_, err = a.client.Devices().List(ctx)
	}
	if s := status(err); s == http.StatusForbidden || s == http.StatusNotFound {
		return fmt.Errorf("%w \"devices:core\": %w", ErrMissingScope, err)
	}
	return err
}
