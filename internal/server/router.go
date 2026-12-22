// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package server

import (
	"github.com/arturo/autohost-cloud-api/internal/handler/response"
	"log"
	"net/http"
	"os"
	"strings"

	"github.com/go-chi/chi/middleware"
	"github.com/go-chi/chi/v5"
	"go.uber.org/fx"

	"github.com/arturo/autohost-cloud-api/api"
	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/core/node"
	"github.com/arturo/autohost-cloud-api/internal/handler"
	handlerMiddleware "github.com/arturo/autohost-cloud-api/internal/handler/middleware"
	"github.com/arturo/autohost-cloud-api/internal/mcpserver"
	"github.com/arturo/autohost-cloud-api/internal/platform/experimental"
)

type RouterParams struct {
	fx.In

	AuthHandler             *handler.AuthHandler
	APITokenHandler         *handler.APITokenHandler  `optional:"true"`
	APITokenService         *identity.APITokenService `optional:"true"`
	OAuthHandler            *handler.OAuthHandler     `optional:"true"`
	UserHandler             *handler.UserHandler      `optional:"true"`
	RBACService             *identity.RBACService
	NodeService             *node.NodeService `optional:"true"`
	NodeHandler             *handler.NodeHandler
	NodeMetricHandler       *handler.NodeMetricHandler
	EnrollmentHandler       *handler.EnrollmentHandler
	HeartbeatsHandler       *handler.HeartbeatsHandler
	NodeCommandHandler      *handler.NodeCommandHandler
	JobsHandler             *handler.JobHandler
	NodeLogHandler          *handler.NodeLogHandler
	NodeContainerHandler    *handler.NodeContainerHandler
	NodeAlertHandler        *handler.NodeAlertHandler
	ScheduledTaskHandler    *handler.ScheduledTaskHandler
	AlertEventHandler       *handler.AlertEventHandler
	ProjectHandler          *handler.ProjectHandler
	PlanHandler             *handler.PlanHandler
	InternalBillingHandler  *handler.InternalBillingHandler
	ServiceMonitorHandler   *handler.ServiceMonitorHandler
	CaddyRouteHandler       *handler.CaddyRouteHandler
	CloudflareTunnelHandler *handler.CloudflareTunnelHandler
	MarketplaceHandler      *handler.MarketplaceHandler
	WebhookHandler          *handler.WebhookHandler
	NodeReportHandler       *handler.NodeReportHandler
	TelegramBotHandler      *handler.TelegramBotHandler
	ExternalLogHandler      *handler.ExternalLogHandler
	VPNHandler              *handler.VPNHandler
	NodeNetworkHandler      *handler.NodeNetworkHandler
	BackupHandler           *handler.BackupHandler
	LogDiagnosticHandler    *handler.LogDiagnosticHandler
	ClusterHandler          *handler.ClusterHandler
	NotificationHandler     *handler.NotificationHandler
	EventsHandler           *handler.EventsHandler `optional:"true"`
	HypervisorHandler       *handler.HypervisorHandler
	VMHandler               *handler.VMHandler
	AppMigrationHandler     *handler.AppMigrationHandler
	NodeTunnelHandler       *handler.NodeTunnelHandler
	DBReplicationHandler    *handler.DBReplicationHandler
	NodeTerminalHandler     *handler.NodeTerminalHandler
	NodeFileHandler         *handler.NodeFileHandler
	PublicShareHandler      *handler.PublicShareHandler
	ConnectorHandler        *handler.ConnectorHandler `optional:"true"`
	AssistantHandler        *handler.AssistantHandler `optional:"true"`
	NodeTokenService        *node.NodeTokenService
}

// NewRouter construye el mux de Chi
func NewRouter(p RouterParams) *chi.Mux {
	r := chi.NewRouter()
	// Unknown routes and methods answer JSON like every other error (chi's default is plain text).
	r.NotFound(func(w http.ResponseWriter, _ *http.Request) {
		response.RespondError(w, http.StatusNotFound, "not found")
	})
	r.MethodNotAllowed(func(w http.ResponseWriter, _ *http.Request) {
		response.RespondError(w, http.StatusMethodNotAllowed, "method not allowed")
	})

	if p.RBACService != nil {
		if p.AuthHandler != nil {
			p.AuthHandler.SetRBACService(p.RBACService)
		}
		if p.NodeHandler != nil {
			p.NodeHandler.SetRBACService(p.RBACService)
		}
		if p.ProjectHandler != nil {
			p.ProjectHandler.SetRBACService(p.RBACService)
		}
		if p.NodeMetricHandler != nil {
			p.NodeMetricHandler.SetRBACService(p.RBACService)
		}
		if p.NodeCommandHandler != nil {
			p.NodeCommandHandler.SetRBACService(p.RBACService)
		}
		if p.JobsHandler != nil {
			p.JobsHandler.SetRBACService(p.RBACService)
		}
		if p.NodeLogHandler != nil {
			p.NodeLogHandler.SetRBACService(p.RBACService)
		}
		if p.NodeContainerHandler != nil {
			p.NodeContainerHandler.SetRBACService(p.RBACService)
		}
		if p.NodeTerminalHandler != nil {
			p.NodeTerminalHandler.SetRBACService(p.RBACService)
		}
		if p.ExternalLogHandler != nil {
			p.ExternalLogHandler.SetRBACService(p.RBACService)
		}
		if p.NodeFileHandler != nil {
			p.NodeFileHandler.SetRBACService(p.RBACService)
		}
		if p.PublicShareHandler != nil {
			p.PublicShareHandler.SetRBACService(p.RBACService)
		}
		if p.NodeAlertHandler != nil {
			p.NodeAlertHandler.SetRBACService(p.RBACService)
		}
		if p.AlertEventHandler != nil {
			p.AlertEventHandler.SetAlertAccess(p.RBACService, p.NodeService)
		}
		if p.NotificationHandler != nil {
			p.NotificationHandler.SetAlertAccess(p.RBACService, p.NodeService)
		}
		if p.ScheduledTaskHandler != nil {
			p.ScheduledTaskHandler.SetRBACService(p.RBACService, p.NodeService)
		}
		if p.ServiceMonitorHandler != nil {
			p.ServiceMonitorHandler.SetRBACService(p.RBACService, p.NodeService)
		}
		if p.CaddyRouteHandler != nil {
			p.CaddyRouteHandler.SetRBACService(p.RBACService)
		}
		if p.MarketplaceHandler != nil {
			p.MarketplaceHandler.SetRBACService(p.RBACService)
		}
		if p.AppMigrationHandler != nil {
			p.AppMigrationHandler.SetRBACService(p.RBACService)
		}
		if p.NodeTunnelHandler != nil {
			p.NodeTunnelHandler.SetRBACService(p.RBACService)
		}
		if p.DBReplicationHandler != nil {
			p.DBReplicationHandler.SetRBACService(p.RBACService)
		}
		if p.NodeNetworkHandler != nil {
			p.NodeNetworkHandler.SetRBACService(p.RBACService)
		}
		if p.BackupHandler != nil {
			p.BackupHandler.SetRBACService(p.RBACService)
		}
		if p.LogDiagnosticHandler != nil {
			p.LogDiagnosticHandler.SetRBACService(p.RBACService)
		}
		if p.HypervisorHandler != nil {
			p.HypervisorHandler.SetRBACService(p.RBACService)
		}
		if p.VMHandler != nil {
			p.VMHandler.SetRBACService(p.RBACService)
		}
		if p.ClusterHandler != nil {
			p.ClusterHandler.SetRBACService(p.RBACService)
		}
		if p.CloudflareTunnelHandler != nil {
			p.CloudflareTunnelHandler.SetRBACService(p.RBACService)
		}
		if p.ConnectorHandler != nil {
			p.ConnectorHandler.SetRBACService(p.RBACService)
		}
		if p.AssistantHandler != nil {
			p.AssistantHandler.SetRBACService(p.RBACService)
		}
	}

	// TrustedRealIP runs first so logs and rate limits see the real client IP; it only honors
	// X-Forwarded-For / X-Real-IP from TRUSTED_PROXIES (default: loopback and private ranges).
	r.Use(handlerMiddleware.TrustedRealIP)
	r.Use(handlerMiddleware.RequestLogger)
	r.Use(middleware.Recoverer)
	r.Use(middleware.RequestID)
	r.Use(corsMiddleware)
	r.Use(securityHeaders)
	r.Use(limitRequestBody)

	r.Get("/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"status":"ok","service":"autohost-cloud-api"}`))
	})

	if apiDocsEnabled() {
		mountDocs(r)
	}

	// MCP: the REST API for MCP clients, built from the embedded spec. Each call runs through this same
	// router (set below, once every route is registered) with the client's credentials.
	var mcpHandler *mcpserver.Handler
	if mcpEnabled() {
		h, err := mcpserver.NewHandler(api.OpenAPISpec)
		if err != nil {
			log.Printf("[ERROR] mcp: disabled, could not load the OpenAPI spec: %v", err)
		} else {
			mcpHandler = h
			r.With(handler.MCPAuthChallenge, handlerMiddleware.AuthIdentity).Post("/mcp", h.ServeHTTP)
		}
	}

	// OAuth authorization server for MCP clients that cannot take a pasted token (claude.ai connectors).
	// Its consent endpoints are under /v1/oauth.
	if mcpHandler != nil && p.OAuthHandler != nil {
		r.Get("/.well-known/oauth-protected-resource", p.OAuthHandler.ProtectedResourceMetadata)
		r.Get("/.well-known/oauth-protected-resource/mcp", p.OAuthHandler.ProtectedResourceMetadata)
		r.Get("/.well-known/oauth-authorization-server", p.OAuthHandler.AuthorizationServerMetadata)
		r.Mount("/oauth", p.OAuthHandler.Routes())
	}

	nodeAuthMiddleware := handlerMiddleware.NodeAuth(p.NodeTokenService)

	// Personal API tokens (Authorization: Bearer ahp_...) are accepted by Auth on every user route.
	if p.APITokenService != nil {
		handlerMiddleware.SetAPITokenAuthenticator(handlerMiddleware.NewAPITokenAuthenticator(p.APITokenService))
	}

	r.Route("/v1", func(r chi.Router) {
		r.Mount("/auth", p.AuthHandler.Routes())
		r.Mount("/features", handler.NewFeaturesHandler().Routes())
		if p.APITokenHandler != nil {
			r.Mount("/api-tokens", p.APITokenHandler.Routes())
		}
		if mcpHandler != nil && p.OAuthHandler != nil {
			r.Mount("/oauth", p.OAuthHandler.ConsentRoutes())
		}
		if p.UserHandler != nil {
			r.Mount("/users", p.UserHandler.Routes())
		}
		r.Mount("/nodes", p.NodeHandler.Routes())
		r.Mount("/node-metrics", p.NodeMetricHandler.Routes(nodeAuthMiddleware))
		r.Mount("/enrollments", p.EnrollmentHandler.Routes(nodeAuthMiddleware))
		r.Mount("/heartbeats", p.HeartbeatsHandler.Routes(nodeAuthMiddleware))
		r.Mount("/node-commands", p.NodeCommandHandler.Routes(nodeAuthMiddleware))
		r.Mount("/jobs", p.JobsHandler.Routes())
		r.Mount("/node-logs", p.NodeLogHandler.Routes())
		r.Mount("/node-containers", p.NodeContainerHandler.Routes())
		r.Mount("/nodes/{nodeId}/terminal", p.NodeTerminalHandler.NodeScopedRoutes())
		r.Mount("/node-files", p.NodeFileHandler.InternalTransferRoutes())
		r.Mount("/nodes/{nodeId}/files", p.NodeFileHandler.NodeScopedRoutes())
		r.Mount("/file-shares", p.PublicShareHandler.OwnerShareRoutes())
		r.Mount("/public-shares", p.PublicShareHandler.PublicPortalRoutes())
		r.Mount("/tailscale-funnel", p.PublicShareHandler.FunnelRoutes())
		r.Mount("/node-alerts", p.NodeAlertHandler.Routes())
		r.Mount("/scheduled-tasks", p.ScheduledTaskHandler.Routes())
		r.Mount("/alert-events", p.AlertEventHandler.Routes())
		r.Mount("/projects", p.ProjectHandler.Routes())
		if p.ConnectorHandler != nil {
			r.Mount("/connectors", p.ConnectorHandler.Routes())
			r.Mount("/connector-variables", p.ConnectorHandler.VariableRoutes())
			r.Mount("/connector-groups", p.ConnectorHandler.GroupRoutes())
		}
		if p.AssistantHandler != nil {
			r.Mount("/assistant", p.AssistantHandler.Routes())
		}
		r.Mount("/plans", p.PlanHandler.Routes())
		r.Mount("/admin", p.PlanHandler.AdminRoutes())
		// Billing service only (BILLING_SERVICE_TOKEN); 404 while the token is not configured.
		r.Mount("/internal", p.InternalBillingHandler.Routes())
		// Links to the billing service (BILLING_URL); 404 while it is not configured.
		r.Mount("/billing", p.InternalBillingHandler.LinkRoutes())
		r.Mount("/service-monitors", p.ServiceMonitorHandler.Routes())
		r.Mount("/caddy-routes", p.CaddyRouteHandler.Routes())
		r.Mount("/cloudflare-tunnel", p.CloudflareTunnelHandler.Routes())
		r.Mount("/marketplace", p.MarketplaceHandler.Routes())
		r.Mount("/webhooks", p.WebhookHandler.Routes())
		r.Mount("/reports", p.NodeReportHandler.Routes())
		r.Mount("/telegram-bots", p.TelegramBotHandler.Routes())
		r.Mount("/external-logs", p.ExternalLogHandler.UserLogRoutes())
		r.Mount("/external-logs/ingest", p.ExternalLogHandler.IngestRoutes())
		r.Mount("/external-log-tokens", p.ExternalLogHandler.UserTokenRoutes())
		r.Mount("/vpn", p.VPNHandler.Routes(nodeAuthMiddleware))
		r.Mount("/backups", p.BackupHandler.Routes(nodeAuthMiddleware))
		r.Mount("/log-diagnostics", p.LogDiagnosticHandler.Routes())
		// Experimental: 404 unless EXPERIMENTAL_FEATURES enables them.
		r.With(handlerMiddleware.RequireFeature(experimental.Clusters)).Mount("/clusters", p.ClusterHandler.Routes())
		r.Mount("/notifications", p.NotificationHandler.Routes())
		if p.EventsHandler != nil {
			r.Mount("/events", p.EventsHandler.Routes())
		}
		r.Mount("/hypervisors", p.HypervisorHandler.Routes())
		r.Mount("/vms", p.VMHandler.VMRoutes())
		r.Mount("/nodes/{nodeId}/vms", p.VMHandler.NodeScopedVMRoutes())
		r.Mount("/nodes/{nodeId}/migrations", p.AppMigrationHandler.NodeScopedRoutes())
		r.Mount("/nodes/{nodeId}/cloudflare-tunnel", p.NodeTunnelHandler.NodeScopedRoutes())
		r.With(handlerMiddleware.RequireFeature(experimental.Clusters)).
			Mount("/db-replication/groups", p.DBReplicationHandler.Routes())
		// Agent → POST /v1/agent/network-stats
		r.Mount("/agent/network-stats", p.NodeNetworkHandler.Routes(nodeAuthMiddleware))
		// Frontend → GET /v1/node-network/{nodeId}
		r.Mount("/node-network", p.NodeNetworkHandler.NodeRoutes())
	})

	// Custom API tokens may only write through routes guarded by requireNodePerm.
	handlerMiddleware.SetNodePermRoutes(r, nodePermRoutes(r))

	if mcpHandler != nil {
		mcpHandler.SetAPI(r)
	}
	if p.AssistantHandler != nil {
		p.AssistantHandler.SetAPI(r)
	}

	return r
}

// mcpEnabled reports whether /mcp is served (MCP_ENABLED, default true).
func mcpEnabled() bool {
	return !strings.EqualFold(strings.TrimSpace(os.Getenv("MCP_ENABLED")), "false")
}

// corsMiddleware only grants cross-origin access (with credentials) to origins listed in FRONTEND_URL or
// served from the API's own hostname. Previously, without FRONTEND_URL, any Origin was reflected together
// with Access-Control-Allow-Credentials, letting any website make authenticated requests.
func corsMiddleware(next http.Handler) http.Handler {
	allowed := handlerMiddleware.AllowedOrigins()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Origin")
		origin := r.Header.Get("Origin")
		if origin != "" && handlerMiddleware.IsAllowedOrigin(origin, r.Host, allowed) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Requested-With, Upgrade, Connection, X-Share-Token")
		}
		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusOK)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// securityHeaders adds hardening headers to every response.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		next.ServeHTTP(w, r)
	})
}

// limitRequestBody caps incoming request bodies at 2 MB to prevent memory
// exhaustion attacks, exempting large streaming uploads like backups.
func limitRequestBody(next http.Handler) http.Handler {
	const maxBytes = 2 << 20 // 2 MB
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/backups/upload/") ||
			strings.Contains(r.URL.Path, "/node-files/") ||
			strings.Contains(r.URL.Path, "/public-shares/") ||
			strings.Contains(r.URL.Path, "/files/upload") {
			next.ServeHTTP(w, r)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
		next.ServeHTTP(w, r)
	})
}
