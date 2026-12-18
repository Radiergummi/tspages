package deploy

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"tspages/internal/auth"
	"tspages/internal/notify"
	"tspages/internal/storage"
	"tspages/internal/telemetry"
	"tspages/internal/tsservice"
)

// SiteManager manages per-site tsnet server lifecycle.
type SiteManager interface {
	EnsureServer(site string) error
	StopServer(site string) error
	Hosting(site string) tsservice.Hosting
}

type DeployResponse struct {
	DeploymentID string `json:"deployment_id"`
	Site         string `json:"site"`
	URL          string `json:"url"`
	Hosting      string `json:"hosting,omitempty"`
	HostingError string `json:"hosting_error,omitempty"`
}

type Handler struct {
	store          *storage.Store
	manager        SiteManager
	maxUploadMB    int
	maxDeployments int
	dnsSuffix      string
	notifier       notify.Notifier
	defaults       storage.SiteConfig
}

// HandlerConfig holds configuration for creating a new deploy Handler.
type HandlerConfig struct {
	Store          *storage.Store
	Manager        SiteManager
	MaxUploadMB    int
	MaxDeployments int
	DNSSuffix      string
	Notifier       notify.Notifier
	Defaults       storage.SiteConfig
}

func NewHandler(cfg HandlerConfig) *Handler {
	return &Handler{
		store:          cfg.Store,
		manager:        cfg.Manager,
		maxUploadMB:    cfg.MaxUploadMB,
		maxDeployments: cfg.MaxDeployments,
		dnsSuffix:      cfg.DNSSuffix,
		notifier:       cfg.Notifier,
		defaults:       cfg.Defaults,
	}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	site := r.PathValue("site")
	if !storage.ValidSiteNameForSuffix(site, h.dnsSuffix) {
		http.Error(w, "invalid site name", http.StatusBadRequest)
		return
	}

	caps := auth.CapsFromContext(r.Context())
	if !auth.CanDeploy(caps, site) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	maxBytes := int64(h.maxUploadMB) << 20
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			http.Error(w, "upload too large", http.StatusRequestEntityTooLarge)
		} else {
			http.Error(w, "reading upload", http.StatusBadRequest)
		}
		return
	}

	if len(body) == 0 {
		http.Error(w, "empty upload", http.StatusBadRequest)
		return
	}

	var id, deployDir string
	for range 10 {
		id = storage.NewDeploymentID()
		var err error
		deployDir, err = h.store.CreateDeployment(site, id)
		if err == nil {
			break
		}
		if !errors.Is(err, storage.ErrDeploymentExists) {
			http.Error(w, "creating deployment", http.StatusInternalServerError)
			return
		}
	}
	if deployDir == "" {
		http.Error(w, "creating deployment: too many ID collisions", http.StatusInternalServerError)
		return
	}

	contentDir := filepath.Join(deployDir, "content")
	if err := os.MkdirAll(contentDir, 0755); err != nil {
		os.RemoveAll(deployDir)
		http.Error(w, "creating content dir", http.StatusInternalServerError)
		return
	}

	// Build identity and manifest early so failed deployments have metadata.
	identity := auth.IdentityFromContext(r.Context())
	deployedBy := identity.DisplayName
	if deployedBy == "" {
		deployedBy = identity.LoginName
	}
	comment := r.URL.Query().Get("comment")
	if comment == "" {
		comment = r.Header.Get("Comment")
	}
	writeManifest := func(size int64) error {
		return h.store.WriteManifest(site, id, storage.Manifest{
			Site:            site,
			ID:              id,
			CreatedAt:       time.Now(),
			CreatedBy:       deployedBy,
			CreatedByAvatar: identity.ProfilePicURL,
			SizeBytes:       size,
			Comment:         comment,
		})
	}
	// markFailed writes a manifest (if possible) and marks the deployment as failed.
	markFailed := func(size int64, reason string) {
		if err := writeManifest(size); err != nil {
			slog.Warn("writing manifest for failed deployment", "component", "deploy", "site", site, "deployment", id, "err", err)
		}
		if files, err := h.store.ListDeploymentFiles(site, id); err == nil {
			if err := h.store.WriteFileIndex(site, id, files); err != nil {
				slog.Warn("writing file index for failed deployment", "component", "deploy", "site", site, "deployment", id, "err", err)
			}
		}
		if err := h.store.MarkFailed(site, id, reason); err != nil {
			slog.Warn("marking deployment as failed", "component", "deploy", "site", site, "deployment", id, "err", err)
		}
	}

	extractReq := ExtractRequest{
		Body:               body,
		Query:              r.URL.Query().Get("format"),
		ContentType:        r.Header.Get("Content-Type"),
		ContentDisposition: r.Header.Get("Content-Disposition"),
		Filename:           r.PathValue("filename"),
	}
	extractedBytes, err := Extract(extractReq, contentDir, maxBytes)
	if err != nil {
		markFailed(0, fmt.Sprintf("extracting upload: %v", err))
		h.fireDeployFailed(site, err)
		http.Error(w, fmt.Sprintf("extracting upload: %v", err), http.StatusBadRequest)
		return
	}

	// Write manifest now that we know the extracted size.
	if err := writeManifest(extractedBytes); err != nil {
		os.RemoveAll(deployDir)
		http.Error(w, "writing manifest", http.StatusInternalServerError)
		return
	}

	// Build site config from _redirects, _headers, and tspages.toml.
	// tspages.toml values take priority over _redirects/_headers.
	var siteCfg storage.SiteConfig
	hasConfig := false

	// Parse _redirects file (lower priority).
	redirectsPath := filepath.Join(contentDir, "_redirects")
	if data, err := os.ReadFile(redirectsPath); err == nil {
		rules, err := storage.ParseRedirectsFile(data)
		if err != nil {
			markFailed(extractedBytes, fmt.Sprintf("invalid _redirects: %v", err))
			h.fireDeployFailed(site, err)
			http.Error(w, fmt.Sprintf("invalid _redirects: %v", err), http.StatusBadRequest)
			return
		}
		siteCfg.Redirects = rules
		if err := os.Remove(redirectsPath); err != nil && !os.IsNotExist(err) {
			slog.Warn("removing _redirects", "component", "deploy", "err", err)
		}
		hasConfig = hasConfig || len(rules) > 0
	}

	// Parse _headers file (lower priority).
	headersPath := filepath.Join(contentDir, "_headers")
	if data, err := os.ReadFile(headersPath); err == nil {
		hdrs, err := storage.ParseHeadersFile(data)
		if err != nil {
			markFailed(extractedBytes, fmt.Sprintf("invalid _headers: %v", err))
			h.fireDeployFailed(site, err)
			http.Error(w, fmt.Sprintf("invalid _headers: %v", err), http.StatusBadRequest)
			return
		}
		siteCfg.Headers = hdrs
		if err := os.Remove(headersPath); err != nil && !os.IsNotExist(err) {
			slog.Warn("removing _headers", "component", "deploy", "err", err)
		}
		hasConfig = hasConfig || len(hdrs) > 0
	}

	// Parse tspages.toml (higher priority — merges over _redirects/_headers).
	configPath := filepath.Join(contentDir, "tspages.toml")
	if configData, err := os.ReadFile(configPath); err == nil {
		tomlCfg, err := storage.ParseSiteConfig(configData)
		if err != nil {
			markFailed(extractedBytes, fmt.Sprintf("invalid tspages.toml: %v", err))
			h.fireDeployFailed(site, err)
			http.Error(w, fmt.Sprintf("invalid tspages.toml: %v", err), http.StatusBadRequest)
			return
		}
		siteCfg = tomlCfg.Merge(siteCfg)
		if err := os.Remove(configPath); err != nil && !os.IsNotExist(err) {
			slog.Warn("removing tspages.toml", "component", "deploy", "err", err)
		}
		hasConfig = true
	}

	if hasConfig {
		if err := siteCfg.Validate(); err != nil {
			markFailed(extractedBytes, fmt.Sprintf("invalid config: %v", err))
			h.fireDeployFailed(site, err)
			http.Error(w, fmt.Sprintf("invalid config: %v", err), http.StatusBadRequest)
			return
		}
		if err := h.store.WriteDeploymentConfig(site, id, siteCfg); err != nil {
			markFailed(extractedBytes, fmt.Sprintf("writing site config: %v", err))
			http.Error(w, "writing site config", http.StatusInternalServerError)
			return
		}
	}

	// Cache the file index so ListDeploymentFiles can skip hashing later.
	if files, err := h.store.ListDeploymentFiles(site, id); err != nil {
		slog.Warn("listing deployment files", "component", "deploy", "site", site, "deployment", id, "err", err)
	} else if err := h.store.WriteFileIndex(site, id, files); err != nil {
		slog.Warn("writing file index", "component", "deploy", "site", site, "deployment", id, "err", err)
	}

	// Extract preview metadata from the site's index page.
	indexFile := "index.html"
	if hasConfig && siteCfg.IndexPage != "" {
		indexFile = siteCfg.IndexPage
	}
	preview := storage.ExtractPreview(contentDir, indexFile)
	if (preview != storage.Preview{}) {
		if err := h.store.WritePreview(site, id, preview); err != nil {
			slog.Warn("writing preview", "component", "deploy", "site", site, "deployment", id, "err", err)
		}
	}

	if err := h.store.MarkComplete(site, id); err != nil {
		os.RemoveAll(deployDir)
		http.Error(w, "finalizing deployment", http.StatusInternalServerError)
		return
	}

	if r.URL.Query().Get("activate") != "false" {
		if err := h.store.ActivateDeployment(site, id); err != nil {
			http.Error(w, "activating deployment", http.StatusInternalServerError)
			return
		}
		if err := h.manager.EnsureServer(site); err != nil {
			slog.Warn("site deployed but server failed to start", "component", "deploy", "site", site, "err", err)
		}
	}

	// Clean up old deployments, keeping the configured maximum.
	if h.maxDeployments > 0 {
		if n, err := h.store.CleanupOldDeployments(site, h.maxDeployments); err != nil {
			slog.Warn("cleaning old deployments", "component", "deploy", "site", site, "err", err)
		} else if n > 0 {
			slog.Info("cleaned old deployments", "component", "deploy", "count", n, "site", site)
		}
	}

	telemetry.CountDeploy(site, extractedBytes)

	resp := DeployResponse{
		DeploymentID: id,
		Site:         site,
		URL:          fmt.Sprintf("https://%s.%s/", site, h.dnsSuffix),
	}
	hosting := h.manager.Hosting(site)
	resp.Hosting, resp.HostingError = hosting.Status, hosting.Error
	writeJSON(w, resp)

	if h.notifier != nil {
		resolvedCfg, _ := h.store.ResolveConfig(site, h.defaults)
		meta := map[string]any{
			"site":          site,
			"deployment_id": id,
			"created_by":    deployedBy,
			"url":           resp.URL,
			"size_bytes":    extractedBytes,
		}
		if comment != "" {
			meta["comment"] = comment
		}
		h.notifier.Fire("deploy.success", site, resolvedCfg, meta)
	}
}

func (h *Handler) fireDeployFailed(site string, err error) {
	if h.notifier == nil {
		return
	}
	resolvedCfg, _ := h.store.ResolveConfig(site, h.defaults)
	h.notifier.Fire("deploy.failed", site, resolvedCfg, map[string]any{
		"site":  site,
		"error": err.Error(),
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Warn("encoding JSON response", "component", "deploy", "err", err)
	}
}
