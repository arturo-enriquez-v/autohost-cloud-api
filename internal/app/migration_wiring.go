// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package app

import (
	"github.com/arturo/autohost-cloud-api/internal/core/apps"
	grpcserver "github.com/arturo/autohost-cloud-api/internal/grpc"
)

// WireAppMigrations advances app migrations when their export or import job reports. It is invoked in every
// SERVICE_MODE, like WireBackupReplication: results arrive in the process that holds the gRPC streams.
func WireAppMigrations(grpc *grpcserver.NodeAgentServer, runner *apps.MigrationRunner) {
	grpc.OnJobResult(runner.HandleJobResult)
}
