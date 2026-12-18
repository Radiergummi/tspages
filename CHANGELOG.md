# Changelog

All notable changes to tspages are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.9.0] - 2026-12-18

### Added

- Private sites can be hosted as Tailscale Services on the control plane device
  (`tailscale.services` or `TSPAGES_SERVICES`), so the tailnet holds one device instead of one per
  site. Public sites keep their own device, and Tailscale's default limit is 10 services per
  tailnet. In this mode, the site page, the site health endpoint, the deploy response and
  `tspages deploy` show whether a site's service is approved, pending approval, blocked by an old
  device holding the name, or failed. tspages only changes or deletes services it created itself
  (comment `managed-by: tspages (<hostname>, <node ID>)`), so services defined by hand or by another
  tspages instance in the same tailnet are left alone; a site whose name such a service already
  holds shows an error and isn't offered as a host for it. A site's old device is deleted only once
  its service can be defined. See the configuration docs ("Services mode").

### Changed

- The admin UI and the deploy API answer as soon as tspages starts, instead of after every site
  has started.
- Updated the embedded Tailscale client to 1.106.6.

### Fixed

- Saving a site's settings replaces its config file in one step, so a deploy at the same moment
  can no longer read it half-written and treat the site as private.

## [0.8.0] - 2026-12-16

### Added

- The admin UI shows the tspages logo in the header, and uses it as the browser tab icon and iOS
  home-screen icon. The header logo and tab icon follow the system light/dark setting.
- Tailscale OAuth client secrets can be used directly as `auth_key` (or `TS_AUTHKEY`): tsnet
  exchanges the secret for a short-lived API token and mints a per-registration auth key, so
  keys are consumed at registration time and never held long enough to expire. `tailscale.tags`
  (or `TSPAGES_TAGS`) sets the tags advertised by every server and applied to the minted keys,
  and is required when using an OAuth secret. A bare secret gets `?ephemeral=false` merged in so
  nodes are not registered as ephemeral; other query parameters stay the operator's choice.
- `TSPAGES_DEFAULTS_*` environment variables for the simple `[defaults]` settings (`public`,
  `spa_routing`, `html_extensions`, `analytics`, `directory_listing`, `index_page`,
  `not_found_page`, `trailing_slash`).
- tspages now starts without a config file at the default path, using defaults and environment
  variables.
- Sites and the control plane redirect plain HTTP on port 80 to HTTPS on their full MagicDNS name,
  so typing a short name like `docs/` into a browser works. Allow port 80 in your tailnet grant to
  use it (`"ip": ["80", "443"]`).

### Changed

- **Breaking:** the Docker image runs as the unprivileged user `tspages` (UID 10001) instead of
  root. Existing volumes and bind mounts are owned by root and must be handed over once before
  upgrading; see the Docker section of the configuration docs for the command.
- The Docker image reports its release version (`tspages version`) instead of `dev`.
- **Breaking:** environment variables now take precedence over `tspages.toml`. Previously a value
  in the config file silently shadowed the matching environment variable.
- `[defaults]` values are validated at startup: invalid `trailing_slash`, `index_page`,
  `not_found_page`, `headers`, or `redirects` values -- from the environment or the config file --
  now fail startup instead of being silently ignored.
- Archives with more than 100,000 entries (files and directories) are rejected, so an upload can't
  fill the disk with empty files.
- Sites and the control plane close connections that take longer than 10 seconds to send their
  request headers, or that stay idle for more than 2 minutes. This protects public (Funnel) sites
  from clients that open connections and never finish their request.
- Building tspages from source now requires Go 1.27.4 or newer, as required by the updated
  Tailscale client library (v1.106).

### Fixed

- The admin UI in the published Docker image rendered without most of its styling (no page
  background, broken navigation bar). The image now ships the same stylesheet as a local build.
- A request path with an encoded leading slash (such as `/%2Fevil.com/`) could make a site redirect
  to another host: trailing-slash normalization, clean-URL redirects, redirect rules with a `*`
  splat target, and the redirect after a form submission all produced protocol-relative `Location`
  headers. Those redirects now always stay on the site.
- Release binaries and the Docker image are built with Go 1.27.5, which fixes a standard-library
  vulnerability in HTTP/2 handling ([GO-2026-7052](https://pkg.go.dev/vuln/GO-2026-7052)).
- Archives containing a file or directory whose name starts with two dots, such as `..config`, were
  rejected as path traversal. They now deploy; such files are still not served.
- A failed write of an extracted archive file (for example, a full disk) could go unnoticed and
  leave a truncated file in the deployment. The deployment now fails instead.
- A request that arrived while a deployment was being activated could be answered with a mix of
  the old and the new deployment's state, such as a wrong 404 or a stale `304 Not Modified`.

## [0.7.0] - 2026-03-06

### Changed

- Extracted `run()` function in the server entrypoint so deferred cleanup (database, recorder,
  tsnet) always runs on early startup errors instead of being skipped by `os.Exit`.
- Added `golangci-lint` v2 configuration and resolved all 16 lint findings across the codebase:
  unchecked error returns, ineffectual assignments, errorlint wrapping, and gocritic suggestions.

## [0.6.0] - 2026-03-04

### Added

- Per-user token bucket rate limiting in three tiers (mutate, submit, query) to protect against
  abuse on deploy endpoints, form submissions, and expensive analytics queries. Configurable via
  `[rate_limits]` in `tspages.toml`; rate of 0 disables a tier. Enabled by default with sensible
  limits.
- Grid view for the sites index with preview cards showing og:image, favicon, and description
  extracted from each site's index page at deploy time. Toggle between list and grid views; the
  preference is saved in the browser. Preview metadata is also available in the sites API response.
- Form processing for static sites. Enable with `[forms] enabled = true` in `tspages.toml` to
  accept POST submissions on any path. Submissions are stored in SQLite and optionally forwarded via
  `form.submission` webhook events.
- Form metadata via `[[forms.endpoints]]` in `tspages.toml` for adding names, descriptions, and
  field labels/types to forms. Unannotated forms infer display names automatically.
- Smart column summaries in the submissions table: numeric fields show min–max and average,
  categorical fields show unique count, and free-text fields omit the stat. Configurable per-field
  via the `aggregate` option in field descriptors.
- Submissions API: list, get, delete, bulk delete, and CSV/JSON export at
  `/sites/{site}/submissions`.
- Submissions admin UI with transposed table view, grouped by form path, with CSV export.
- Per-row actions menu on submissions table with "View details" (full submission data overlay) and
  "Delete" (admin-only) actions, using the HTML Popover API.
- Column sorting on the submissions table. Click any column header to sort; click again to toggle
  direction. Supports sorting by submitter, date, and any dynamic field column via the `sort`
  query parameter (e.g. `sort=-date,email`).
- Submission analytics on the submissions page: time-series chart, summary cards (total submissions,
  unique submitters, form count), hourly submission pattern, and per-form breakdown chart.
- Submission analytics JSON API at `GET /sites/{site}/submissions/analytics.json`.
- Browser push notifications for form submissions. Subscribe from the submissions page to receive
  instant notifications when a specific form receives a submission, using the Web Push API
  (RFC 8030). Subscriptions are per-form and per-browser — subscribe to individual forms
  independently. Expired subscriptions are cleaned up automatically.
- Submission detail page at `/sites/{site}/submissions/{id}` with full metadata (submitter, date,
  form path, node, IP) and all form fields. Clicking a push notification now opens the detail page
  instead of showing raw JSON. The submissions list links directly to detail pages instead of using
  popover modals.
- Push subscriptions admin page at `/sites/{site}/push/subscriptions` listing all push notification
  subscribers for a site with form path, subscriber, and endpoint.
- Onboarding empty states for webhooks and submissions pages: when no data exists yet, a guided
  setup screen with numbered steps and code snippets replaces the empty table.

### Changed

- Deployment, submission, and webhook IDs now use prefixed base58 format (e.g. `dep_Ab3Xyz12`)
  instead of 8-character hex strings. Existing deployments are unaffected, but external tooling that
  pattern-matches hex-only IDs in API responses, Atom feeds, or webhook payloads will need updating.
- Push notification subscription endpoints moved from `/push/subscribe` to
  `/sites/{site}/push/subscriptions`. The site is now part of the URL path instead of the request
  body. This is a breaking change for direct API consumers; the browser UI is updated automatically.
- The SQLite database file has been renamed from `analytics.db` to `tspages.db` to reflect that it
  now stores submissions, webhooks, and push subscriptions in addition to analytics. Existing
  installations are migrated automatically on startup.

### Security

- CSRF protection on all state-changing endpoints (POST, PUT, DELETE, PATCH) using Go 1.25's
  `http.CrossOriginProtection`. Cross-origin browser requests are rejected via `Sec-Fetch-Site` /
  `Origin` header checks. Non-browser API clients (CLI, webhooks) are unaffected.

### Fixed

- `form.submission` webhook payloads now send multi-value fields (checkboxes, multi-selects) as JSON
  arrays instead of RS-encoded strings. Scalar fields are unchanged.
- Site config changes made via the admin dashboard or API (e.g. enabling directory listing) now take
  effect immediately instead of requiring a new deployment.
- Directory listing now works for the root path (`/`) on sites without an index page.

## [0.5.0] - 2026-03-02

### Added

- Deployment comments. Use `tspages deploy -m "your message"` or pass a `?comment=` query parameter
  (with `Comment` header fallback) to attach a human-readable note to a deployment. Comments are
  shown in the admin dashboard, Atom feeds, and webhook payloads.
- Site-level configuration can now be edited from the admin dashboard and API
  (`GET`/`PATCH /sites/{site}/config`). Values set in `tspages.toml` at deploy time take priority
  over site-level settings.

- The config edit form uses a `<details>` disclosure element with `<form method="POST">`, so the
  core edit/save flow works without JavaScript. JS provides progressive enhancement only (mutual
  exclusion, webhook field dependencies).

### Changed

- Content-type sniffing is now disabled for files with unknown extensions. Previously Go's stdlib
  would read the first 512 bytes to guess; now an empty Content-Type is sent instead.
- Compressed responses (gzip/brotli) now carry encoding-specific ETags (e.g. `"id:path-br"`),
  preventing cache mix-ups between compressed and uncompressed variants. The 304 fast-path
  correctly handles both plain and suffixed ETags.
- Precompressed files now include an explicit `Content-Length` header, allowing clients to display
  accurate download progress.
- Non-compressible file types (images, fonts, etc.) served through the compression wrapper now
  preserve the `sendfile(2)` zero-copy I/O path.
- File descriptor exhaustion now returns 503 with a randomized `Retry-After` header instead of a
  misleading 404.
- Directory listings are capped at 10,000 entries to prevent excessive memory use.
- Serve handler no longer calls `filepath.EvalSymlinks` per request, significantly reducing syscalls
  and allocations on the hot path. Path containment is enforced during deployment.
- Serve handler uses the in-memory file index to answer all existence checks (`os.Stat`) and
  precompressed-file probes (`os.Open` for `.br`/`.gz`), eliminating avoidable syscalls for
  deployments that include a file index.
- Gzip and Brotli compression writers are now pooled via `sync.Pool`, eliminating per-request
  allocations for compressed responses.
- SPA routing and directory listing are now validated as mutually exclusive.
- Webhook URL now requires at least one event, and events/secret require a URL.

### Fixed

- Listener failures (health check, dev server, main server) now trigger a clean shutdown
  instead of calling `log.Fatalf`, which skipped defers and could lose in-flight analytics data.
- Concurrent `EnsureServer` calls for the same site no longer race to start duplicate tsnet
  servers. A per-site guard ensures only one goroutine starts a site at a time; others wait.

## [0.4.0] - 2026-02-28

### Added

- `tspages init` subcommand to generate an annotated `tspages.toml` template. Use `--server` for a
  server config template or run without flags for a per-site deployment config template.
- Public site access via Tailscale Funnel. Set `public = true` in `tspages.toml` to make a site
  accessible from the internet. Tailnet users retain their identity and capabilities; anonymous
  visitors get read-only access. Requires the `funnel` node attribute in your tailnet policy.
- On-the-fly Brotli compression for compressible responses. Previously only precompressed `.br`
  files were served; now responses are compressed with Brotli dynamically when no precompressed
  variant exists and the client supports it. Brotli is preferred over gzip when both are accepted.
- Environment variable overrides for all server configuration fields. Every `[tailscale]` and
  `[server]` setting can now be set via `TSPAGES_*` environment variables (e.g.
  `TSPAGES_HOSTNAME`, `TSPAGES_DATA_DIR`, `TSPAGES_MAX_UPLOAD_MB`). Config file values always
  take precedence over environment variables.
- Go linting with golangci-lint. Enabled linters: staticcheck, govet, errcheck, gosec, revive,
  gocritic, misspell, and others. Run `make lint` locally or see the `lint-go` CI job.
- `make lint`, `make test` targets with Go and JS sub-targets (`lint-go`, `lint-js`, `test-go`,
  `test-js`). Tests now run with the race detector enabled.

### Changed

- Site configuration, deployment ID, and content root are now cached in memory instead of
  re-read from disk on every request. The cache is invalidated automatically on deployment.
  This eliminates multiple filesystem syscalls (symlink reads, EvalSymlinks) from the serving
  hot path.
- SQLite databases now use versioned migrations (`PRAGMA user_version`). Upgrading the tspages
  binary automatically migrates analytics and webhook databases to the latest schema — no manual
  steps required regardless of which version created the database.
- Prometheus histogram buckets for HTTP request duration are now tuned for static file serving
  (sub-millisecond to 1s) instead of using the default buckets.
- Webhook retries no longer hold a concurrency slot while sleeping between attempts, freeing
  slots for other deliveries during the retry backoff window.
- The per-site public/Funnel flag now uses an atomic boolean for explicit concurrency safety.
- Route registration in `main.go` is extracted to a dedicated function, keeping `main` focused on
  lifecycle (config, init, start, shutdown).

### Fixed

- Precompressed files (`.br`, `.gz`) now undergo the same symlink containment check as regular
  files, preventing a potential path traversal via symlinked precompressed assets.
- Avatar image URLs in the admin dashboard now only render for `https://` or relative paths,
  rejecting `javascript:` and other dangerous schemes.

## [0.3.0] - 2026-02-28

### Added

- Site-scoped admin and deploy capabilities with glob pattern matching.

### Fixed

- Webhook SSRF via redirects and URL injection in CLI deploy.
- Site-scoped auth check on webhook detail and retry handlers, preventing
  cross-site information disclosure.
- Consistent `trimSuffix` handling on site feed path values.
- Consistent error logging for health handler JSON encoding and webhook
  delivery attempt queries.

## [0.2.0] - 2026-02-27

### Added

- xz decompression support for `tar.xz` uploads.
- Webhook delivery retry button in admin UI.
- Webhook latency tracking with custom chart tooltips.
- File content hashing for deployment manifests.
- Admin footer with `hide_footer` config option.

### Fixed

- SQLite `busy_timeout` in webhook tests to prevent `SQLITE_BUSY`.
- Invalid `/webhooks/{id}.json` route pattern removed.
- Responsive layout improvements across admin UI.

## [0.1.0] - 2026-02-26

### Added

- Static site hosting on Tailscale networks with per-site tsnet servers.
- ZIP, tar.gz, tar, and markdown/HTML upload support.
- Per-deployment `tspages.toml` configuration.
- Netlify-compatible `_redirects` and `_headers` file parsing.
- SPA routing mode and clean URLs (`.html` extension stripping).
- Custom index and 404 pages.
- Per-path headers and redirects with named params and splats.
- Trailing slash normalization and directory listings.
- Gzip and Brotli compression (on-the-fly and precompressed asset serving).
- Smart `Cache-Control` with immutable hashed assets, ETags, and
  `stale-while-revalidate`.
- HTTP/103 Early Hints for stylesheets and scripts.
- Deploy without activation (`?activate=false`), atomic symlink activation,
  rollback via older deployments, and count-based deployment cleanup.
- Webhook notifications on deploy, failure, site creation, and site deletion,
  with HMAC signing, SSRF protection, delivery logging, and retries.
- Webhook delivery log UI with filtering, pagination, and analytics.
- Admin dashboard with sites overview, deployment detail with file diffs,
  global deployment feed, per-site and cross-site analytics.
- Atom feeds for deployment activity (global and per-site).
- Health check endpoints (`/healthz` and `/sites/{site}/healthz`).
- Help pages with embedded markdown and OpenAPI/Swagger API docs.
- Capability-based auth via Tailscale ACLs (admin, deploy, view, metrics).
- SQLite analytics (request counts, top pages, visitor breakdown).
- Prometheus metrics (request counts/latency, deployment counts/size, active
  sites gauge).
- `tspages deploy` CLI subcommand with server auto-discovery.
- GitHub Actions deploy action.

[Unreleased]: https://github.com/Radiergummi/tspages/compare/v0.9.0...HEAD
[0.9.0]: https://github.com/Radiergummi/tspages/compare/v0.8.0...v0.9.0
[0.8.0]: https://github.com/Radiergummi/tspages/compare/v0.7.0...v0.8.0
[0.7.0]: https://github.com/Radiergummi/tspages/compare/v0.6.0...v0.7.0
[0.6.0]: https://github.com/Radiergummi/tspages/compare/v0.5.0...v0.6.0
[0.5.0]: https://github.com/Radiergummi/tspages/compare/v0.4.0...v0.5.0
[0.4.0]: https://github.com/Radiergummi/tspages/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/Radiergummi/tspages/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/Radiergummi/tspages/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/Radiergummi/tspages/releases/tag/v0.1.0
