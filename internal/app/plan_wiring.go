// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package app

import (
	"github.com/arturo/autohost-cloud-api/internal/core/apps"
	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/core/node"
	"github.com/arturo/autohost-cloud-api/internal/handler"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
	"github.com/arturo/autohost-cloud-api/internal/platform"
)

// WirePlanLimits makes the handlers enforce plan limits and counts the backup copies on this server's disk
// for the backup storage limit. It is invoked in every SERVICE_MODE, and refuses to start with a
// BILLING_SERVICE_TOKEN too short to be safe or a BILLING_URL it cannot use.
func WirePlanLimits(plans *identity.PlanService, nodes *node.NodeService) error {
	if err := middleware.CheckServiceTokenConfig(); err != nil {
		return err
	}
	if err := handler.CheckBillingLinkConfig(); err != nil {
		return err
	}
	plans.RegisterCounter(identity.ResourceBackupStorage, func(userID string) (int64, error) {
		owned, err := nodes.GetByOwner(userID)
		if err != nil {
			return 0, err
		}
		ids := make([]string, 0, len(owned))
		for _, n := range owned {
			ids = append(ids, n.ID)
		}
		return apps.ParentStorageBytes(platform.BackupsDir(), ids)
	})
	handler.UsePlanLimits(plans)
	return nil
}

// parentQuota refuses a copy on the parent disk that the node owner's plan has no room for.
func parentQuota(plans *identity.PlanService, nodes *node.NodeService) func(nodeID string, size int64) error {
	return func(nodeID string, size int64) error {
		n, err := nodes.GetByID(nodeID)
		if err != nil || n == nil || n.OwnerID == nil {
			return err
		}
		return plans.Check(*n.OwnerID, identity.ResourceBackupStorage, size)
	}
}
