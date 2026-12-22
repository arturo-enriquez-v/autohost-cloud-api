// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package app

import (
	"log"
	"os"
	"strings"

	"github.com/arturo/autohost-cloud-api/internal/alerting"
	"github.com/arturo/autohost-cloud-api/internal/core/apps"
	"github.com/arturo/autohost-cloud-api/internal/core/assistant"
	"github.com/arturo/autohost-cloud-api/internal/core/connectors"
	"github.com/arturo/autohost-cloud-api/internal/core/dbreplication"
	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/core/infra"
	"github.com/arturo/autohost-cloud-api/internal/core/jobs"
	"github.com/arturo/autohost-cloud-api/internal/core/network"
	"github.com/arturo/autohost-cloud-api/internal/core/node"
	"github.com/arturo/autohost-cloud-api/internal/dispatcher"
	"github.com/arturo/autohost-cloud-api/internal/events"
	"github.com/arturo/autohost-cloud-api/internal/filetransfer"
	grpcserver "github.com/arturo/autohost-cloud-api/internal/grpc"
	"github.com/arturo/autohost-cloud-api/internal/handler"
	"github.com/arturo/autohost-cloud-api/internal/platform"
	"github.com/arturo/autohost-cloud-api/internal/platform/mailer"
	"github.com/arturo/autohost-cloud-api/internal/platform/secretbox"
	"github.com/arturo/autohost-cloud-api/internal/repository/postgres"
	"github.com/arturo/autohost-cloud-api/internal/scheduler"
	"github.com/redis/go-redis/v9"
	"go.uber.org/fx"
)

var RepositoryModule = fx.Provide(
	fx.Annotate(postgres.NewAuthRepository, fx.As(new(identity.AuthRepository))),
	fx.Annotate(postgres.NewEmailVerificationRepository, fx.As(new(identity.EmailVerificationRepository))),
	fx.Annotate(postgres.NewPasswordResetRepository, fx.As(new(identity.PasswordResetRepository))),
	fx.Annotate(postgres.NewAPITokenRepository, fx.As(new(identity.APITokenRepository))),
	fx.Annotate(postgres.NewOAuthRepository, fx.As(new(identity.OAuthRepository))),
	fx.Annotate(postgres.NewRBACRepository, fx.As(new(identity.RBACRepository))),
	fx.Annotate(postgres.NewNodeRepository, fx.As(new(node.NodeRepository))),
	fx.Annotate(postgres.NewNodeMetricRepository, fx.As(new(node.NodeMetricRepository))),
	fx.Annotate(postgres.NewContainerMetricRepository, fx.As(new(node.ContainerMetricRepository))),
	fx.Annotate(postgres.NewEnrollmentRepository, fx.As(new(node.EnrollmentRepository))),
	fx.Annotate(postgres.NewNodeTokenRepository, fx.As(new(node.NodeTokenRepository))),
	fx.Annotate(postgres.NewNodeCommandRepository, fx.As(new(jobs.NodeCommandRepository))),
	fx.Annotate(postgres.NewJobRepository, fx.As(new(jobs.JobRepository))),
	fx.Annotate(postgres.NewNodeAlertRepository, fx.As(new(node.NodeAlertRepository))),
	fx.Annotate(postgres.NewScheduledTaskRepository, fx.As(new(jobs.ScheduledTaskRepository))),
	fx.Annotate(postgres.NewMarketplaceRepository, fx.As(new(apps.MarketplaceRepository))),
	fx.Annotate(postgres.NewAlertEventRepository, fx.As(new(node.AlertEventRepository))),
	fx.Annotate(postgres.NewPlanRepository, fx.As(new(identity.PlanRepository))),
	fx.Annotate(postgres.NewProjectRepository, fx.As(new(apps.ProjectRepository))),
	fx.Annotate(postgres.NewServiceMonitorRepository, fx.As(new(apps.ServiceMonitorRepository))),
	fx.Annotate(postgres.NewMonitorStatsRepository, fx.As(new(apps.MonitorStatsRepository))),
	fx.Annotate(postgres.NewCaddyRouteRepository, fx.As(new(apps.CaddyRouteRepository))),
	fx.Annotate(postgres.NewReportSettingsRepository, fx.As(new(identity.ReportSettingsRepository))),
	fx.Annotate(postgres.NewTelegramBotRepository, fx.As(new(identity.TelegramBotRepository))),
	fx.Annotate(postgres.NewNetworkStatRepository, fx.As(new(network.NetworkStatRepository))),
	fx.Annotate(postgres.NewExternalLogRepository, fx.As(new(node.ExternalLogRepository))),
	fx.Annotate(postgres.NewBackupRepository, fx.As(new(apps.BackupRepository))),
	fx.Annotate(postgres.NewAppMigrationRepository, fx.As(new(apps.AppMigrationRepository))),
	fx.Annotate(postgres.NewDBReplicationRepository, fx.As(new(dbreplication.Repository))),
	fx.Annotate(postgres.NewGatewayStateRepository, fx.As(new(network.GatewayStateStore))),
	fx.Annotate(postgres.NewNodeTunnelRepository, fx.As(new(network.NodeTunnelRepository))),
	fx.Annotate(postgres.NewLogDiagnosticRepository, fx.As(new(node.LogDiagnosticRepository))),
	fx.Annotate(postgres.NewClusterRepository, fx.As(new(infra.ClusterRepository))),
	fx.Annotate(postgres.NewContainerSettingRepository, fx.As(new(node.ContainerSettingRepository))),
	fx.Annotate(postgres.NewNotificationMarkerRepository, fx.As(new(identity.NotificationMarkerRepository))),
	fx.Annotate(postgres.NewVMRepository, fx.As(new(infra.VMRepository))),
	fx.Annotate(postgres.NewConnectorRepository, fx.As(new(connectors.Repository))),
	fx.Annotate(postgres.NewConnectorVariableRepository, fx.As(new(connectors.VariableRepository))),
	fx.Annotate(postgres.NewConnectorGroupRepository, fx.As(new(connectors.GroupRepository))),
	fx.Annotate(postgres.NewAssistantSettingsRepository, fx.As(new(assistant.SettingsRepository))),
)

var ServiceModule = fx.Provide(
	// Email verification of new accounts (REQUIRE_EMAIL_VERIFICATION) and password reset, with links sent
	// over SMTP; password reset is on whenever SMTP is configured.
	func(repo identity.AuthRepository, verify identity.EmailVerificationRepository, reset identity.PasswordResetRepository) (*identity.AuthService, error) {
		svc := identity.NewAuthService(repo)
		smtp, err := mailer.FromEnv()
		if err != nil {
			return nil, err
		}
		var sender identity.EmailSender
		if smtp != nil {
			sender = smtp
		}
		if err := svc.ConfigureEmailVerification(verify, sender, identity.EmailVerificationRequiredFromEnv()); err != nil {
			return nil, err
		}
		svc.ConfigurePasswordReset(reset, sender)
		return svc, nil
	},
	identity.NewAPITokenService,
	identity.NewOAuthService,
	identity.NewRBACService,
	node.NewNodeService,
	node.NewNodeMetricService,
	node.NewContainerMetricService,
	node.NewContainerSettingService,
	node.NewEnrollmentService,
	node.NewNodeTokenService,
	node.NewLocalNodeBootstrapper,
	jobs.NewNodeCommandService,
	jobs.NewJobService,
	node.NewNodeAlertService,
	jobs.NewScheduledTaskService,
	// New alert events are announced on the panel's event stream (GET /v1/events).
	func(repo node.AlertEventRepository, bus *events.Bus) *node.AlertEventService {
		svc := node.NewAlertEventService(repo)
		svc.SetOnCreated(func(e *node.AlertEvent) {
			bus.Publish(events.Event{Type: events.TypeAlertCreated, NodeID: e.NodeID, Data: map[string]any{
				"alert_type": string(e.AlertType),
			}})
		})
		return svc
	},
	identity.NewPlanService,
	apps.NewProjectService,
	apps.NewServiceMonitorService,
	apps.NewMonitorStatsService,
	apps.NewCaddyRouteService,
	identity.NewReportSettingsService,
	identity.NewTelegramBotService,
	node.NewExternalLogService,
	network.NewNetworkStatService,
	identity.NewNotificationService,
	// Failed scheduled backups are reported (alert event, Telegram, email) wherever their result arrives.
	func(repo apps.BackupRepository, nodes *node.NodeService, alerts *node.NodeAlertService, events *node.AlertEventService, users *identity.AuthService, email *identity.NotificationService) *apps.BackupService {
		svc := apps.NewBackupService(repo)
		svc.SetFailureNotifier(alerting.NewBackupAlerter(nodes, alerts, events, users, email))
		return svc
	},
	node.NewLogDiagnosticService,
	connectors.NewService,
	assistant.NewService,
	fx.Annotate(
		func(repo infra.ClusterRepository, nodeRepo node.NodeRepository, jobService *jobs.JobService, grpc *grpcserver.NodeAgentServer) *infra.ClusterManager {
			return infra.NewClusterManager(repo, nodeRepo, jobService, grpc)
		},
	),
	fx.Annotate(
		func(repo infra.VMRepository, nodeRepo node.NodeRepository, enrollSvc *node.EnrollmentService, jobService *jobs.JobService, grpc *grpcserver.NodeAgentServer) *infra.VMService {
			return infra.NewVMService(repo, nodeRepo, enrollSvc, jobService, grpc)
		},
	),
	// App migrations dispatch through the gRPC server and copy archives with the file transfer service.
	// Each change is announced on the event stream for the source and the target node.
	func(repo apps.AppMigrationRepository, jobService *jobs.JobService, grpc *grpcserver.NodeAgentServer, nodes *node.NodeService, files *filetransfer.Service, market apps.MarketplaceRepository, bus *events.Bus) *apps.MigrationRunner {
		runner := apps.NewMigrationRunner(repo, jobService, grpc, nodes, files, market)
		runner.SetPublisher(func(m *apps.AppMigration) {
			data := map[string]any{"migration_id": m.ID, "app_name": m.AppName, "status": string(m.Status)}
			for _, nodeID := range []string{m.SourceNodeID, m.TargetNodeID} {
				bus.Publish(events.Event{Type: events.TypeAppMigrationUpdated, NodeID: nodeID, Data: data})
			}
		})
		return runner
	},
	// Cloudflare Tunnels run by the nodes; every reported status is announced for the node.
	func(repo network.NodeTunnelRepository, jobService *jobs.JobService, grpc *grpcserver.NodeAgentServer, bus *events.Bus) *network.NodeTunnelService {
		svc := network.NewNodeTunnelService(repo, jobService, grpc)
		svc.SetPublisher(func(nodeID string) {
			bus.Publish(events.Event{Type: events.TypeNodeTunnelUpdated, NodeID: nodeID})
		})
		return svc
	},
	// Database replication seals the replicator's password with SECRETS_ENCRYPTION_KEY; without it, groups
	// cannot be created. Changes are announced for the primary's and the replica's node.
	func(repo dbreplication.Repository, jobService *jobs.JobService, grpc *grpcserver.NodeAgentServer, nodes *node.NodeService, bus *events.Bus) *dbreplication.Service {
		box, err := secretbox.FromEnv()
		if err != nil {
			log.Printf("[WARN] db replication: %v: replicas cannot be created", err)
		} else if !box.Configured() {
			log.Printf("[WARN] db replication: %s is not set, replicas cannot be created", secretbox.EnvKey)
		}
		svc := dbreplication.NewService(repo, jobService, grpc, nodes, box)
		svc.SetPublisher(func(g *dbreplication.Group) {
			data := map[string]any{"group_id": g.ID, "status": string(g.Status), "step": g.Step}
			for _, nodeID := range g.NodeIDs() {
				bus.Publish(events.Event{Type: events.TypeDBReplicationUpdated, NodeID: nodeID, Data: data})
			}
		})
		return svc
	},
)

var HandlerModule = fx.Provide(
	handler.NewAuthHandler,
	handler.NewAPITokenHandler,
	handler.NewOAuthHandler,
	handler.NewUserHandler,
	handler.NewNodeHandler,
	handler.NewNodeMetricHandler,
	handler.NewEnrollmentHandler,
	handler.NewHeartbeatsHandler,
	handler.NewNodeCommandHandler,
	handler.NewNodeLogHandler,
	handler.NewNodeContainerHandler,
	handler.NewNodeAlertHandler,
	handler.NewScheduledTaskHandler,
	handler.NewAlertEventHandler,
	handler.NewPlanHandler,
	handler.NewInternalBillingHandler,
	handler.NewProjectHandler,
	handler.NewServiceMonitorHandler,
	handler.NewCaddyRouteHandler,
	handler.NewCloudflareTunnelHandler,
	handler.NewMarketplaceHandler,
	handler.NewAppMigrationHandler,
	handler.NewNodeTunnelHandler,
	handler.NewDBReplicationHandler,
	handler.NewWebhookHandler,
	handler.NewNodeReportHandler,
	handler.NewTelegramBotHandler,
	handler.NewExternalLogHandler,
	handler.NewVPNHandler,
	handler.NewNodeNetworkHandler,
	handler.NewBackupHandler,
	handler.NewLogDiagnosticHandler,
	handler.NewClusterHandler,
	handler.NewNotificationHandler,
	handler.NewHypervisorHandler,
	handler.NewVMHandler,
	handler.NewNodeTerminalHandler,
	handler.NewNodeFileHandler,
	handler.NewPublicShareHandler,
	handler.NewConnectorHandler,
	handler.NewAssistantHandler,
	handler.NewEventsHandler,
)

var InfraModule = fx.Provide(
	platform.NewPKIManager,
	grpcserver.NewNodeAgentServer,
	filetransfer.NewService,
	provideOptionalRedisClient,
	events.NewBus,
	platform.NewGeminiClient,
	// NodeAgentServer also satisfies ParamDispatcher (used by CaddyRoute and Marketplace handlers).
	fx.Annotate(
		func(s *grpcserver.NodeAgentServer) dispatcher.ParamDispatcher { return s },
	),
	// Agents connect exclusively over gRPC (the legacy WebSocket transport was removed; agents stopped
	// using it in v0.2.0). Exposed as dispatcher.NodeDispatcher (JobHandler) and scheduler.Dispatcher.
	fx.Annotate(
		func(grpc *grpcserver.NodeAgentServer) *dispatcher.MultiDispatcher {
			return dispatcher.NewMultiDispatcher(grpc)
		},
		fx.As(new(dispatcher.NodeDispatcher)),
		fx.As(new(scheduler.Dispatcher)),
	),
	handler.NewJobHandler,
	scheduler.NewScheduler,
	scheduler.NewReportScheduler,
	scheduler.NewCleanupScheduler,
	fx.Annotate(
		func(repo infra.ClusterRepository, jobSvc *jobs.JobService, grpc *grpcserver.NodeAgentServer) *scheduler.AutoscalerScheduler {
			return scheduler.NewAutoscalerScheduler(repo, jobSvc, grpc)
		},
	),
	// The backup scheduler runs backups as their owner, through the same runner as manual backups. The
	// agent uploads archives to the URL manual backups use (the API's VPN or LAN address, or API_PUBLIC_URL).
	func(backupSvc *apps.BackupService, jobSvc *jobs.JobService, grpc *grpcserver.NodeAgentServer, rbac *identity.RBACService, files *filetransfer.Service) *scheduler.BackupScheduler {
		runner := apps.NewBackupRunner(backupSvc, jobSvc, grpc)
		apiURL := func() string { return files.MasterBaseURLOr(strings.TrimRight(os.Getenv("API_URL"), "/")) }
		return scheduler.NewBackupScheduler(backupSvc, runner, grpc, rbac, apiURL)
	},
	// Wire NodeReportHandler as ReportTrigger for the ReportScheduler.
	fx.Annotate(
		func(h *handler.NodeReportHandler) scheduler.ReportTrigger { return h },
	),
)

// provideOptionalRedisClient returns a nil *redis.Client (without error) when
// Redis connection fails or is unavailable, so fx does not fail on startup.
// Handlers and services will fall back to in-memory/direct dispatching.
func provideOptionalRedisClient() *redis.Client {
	client, err := platform.NewRedisClient()
	if err != nil {
		log.Printf("[WARN] redis: no disponible (%v) — funcionando en modo fallback local", err)
		return nil
	}
	return client
}
