// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package app

import (
	"github.com/arturo/autohost-cloud-api/internal/core/dbreplication"
	"github.com/arturo/autohost-cloud-api/internal/core/network"
	grpcserver "github.com/arturo/autohost-cloud-api/internal/grpc"
)

// WireDBReplication advances database replication groups when their jobs report. It is invoked in every
// SERVICE_MODE, like WireAppMigrations.
func WireDBReplication(grpc *grpcserver.NodeAgentServer, svc *dbreplication.Service) {
	grpc.OnJobResult(svc.HandleJobResult)
}

// WireNodeTunnels stores what the nodes report about their Cloudflare Tunnels. It is invoked in every
// SERVICE_MODE, like WireDBReplication.
func WireNodeTunnels(grpc *grpcserver.NodeAgentServer, svc *network.NodeTunnelService) {
	grpc.OnJobResult(svc.HandleJobResult)
}
