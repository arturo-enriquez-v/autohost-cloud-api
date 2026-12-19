// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package app

import (
	"github.com/arturo/autohost-cloud-api/internal/core/apps"
	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/core/node"
	"github.com/arturo/autohost-cloud-api/internal/filetransfer"
)

// WireBackupReplication copies each finished backup to the parent or replica node its configuration asks
// for. It is invoked in every SERVICE_MODE: backup results arrive through gRPC, so it cannot depend on the
// HTTP handlers being built. It is not set when BackupService is constructed because the file transfer
// service needs the gRPC server, which itself needs BackupService.
// Copies to the parent disk respect the node owner's backup storage limit.
func WireBackupReplication(backupSvc *apps.BackupService, files *filetransfer.Service, nodes *node.NodeService, plans *identity.PlanService) {
	m := apps.NewBackupFileManager(backupSvc, nodes, files)
	m.SetParentQuota(parentQuota(plans, nodes))
	backupSvc.SetOnJobCompleted(m.ReplicateAfterJob)
}
