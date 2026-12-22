// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package server_test

import (
	"testing"

	"go.uber.org/fx"

	"github.com/arturo/autohost-cloud-api/internal/app"
	"github.com/arturo/autohost-cloud-api/internal/server"
)

// TestDependencyGraph validates the fx graph cmd/api builds for each SERVICE_MODE without invoking any
// constructor, so a missing or mis-wired dependency (or a cycle) fails here instead of at startup.
func TestDependencyGraph(t *testing.T) {
	schedulers := []any{
		server.StartScheduler,
		server.StartReportScheduler,
		server.StartCleanupScheduler,
		server.StartAutoscalerScheduler,
		server.StartBackupScheduler,
	}
	modes := map[string][]any{
		"all":    append([]any{server.StartHTTPServer, server.StartGRPCServer}, schedulers...),
		"http":   append([]any{server.StartHTTPServer}, schedulers...),
		"grpc":   {server.StartGRPCServer},
		"worker": schedulers,
	}
	for mode, invokes := range modes {
		t.Run(mode, func(t *testing.T) {
			// Invoked in every mode, as in cmd/api.
			invokes = append([]any{app.WireBackupReplication, app.WirePlanLimits, app.WireAppMigrations, app.WireDBReplication, app.WireNodeTunnels}, invokes...)
			err := fx.ValidateApp(
				fx.Provide(app.ProvideDB),
				app.RepositoryModule,
				app.ServiceModule,
				app.HandlerModule,
				app.InfraModule,
				fx.Provide(server.NewRouter),
				fx.Invoke(invokes...),
			)
			if err != nil {
				t.Fatalf("invalid dependency graph: %v", err)
			}
		})
	}
}
