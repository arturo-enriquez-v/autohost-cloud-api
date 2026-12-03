// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"context"
	"log"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/core/node"
)

// alertAccess finds the nodes whose alerts a user may read. Alert events are stored for the node's owner
// (or the user a backup alert is for); members of shared nodes see them through alerts:read.
type alertAccess struct {
	rbac  *identity.RBACService
	nodes *node.NodeService
}

// visibleNodeIDs returns the nodes on which userID has alerts:read. It is nil without RBAC (only the
// alerts addressed to the user are shown then).
func (a alertAccess) visibleNodeIDs(ctx context.Context, userID string) []string {
	if a.rbac == nil || a.nodes == nil || userID == "" {
		return nil
	}
	all, err := a.nodes.GetAll()
	if err != nil {
		log.Printf("[ERROR] list nodes for alert visibility of user %s: %v", userID, err)
		return nil
	}
	var ids []string
	for _, n := range all {
		if ok, err := a.rbac.HasNodePermission(ctx, userID, n.ID, identity.PermAlertsRead); err == nil && ok {
			ids = append(ids, n.ID)
		}
	}
	return ids
}
