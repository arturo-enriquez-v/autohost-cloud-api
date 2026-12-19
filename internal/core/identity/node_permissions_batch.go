// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package identity

import (
	"context"
	"slices"
)

// NodeRef is a node with the ownership data a permission check needs, as node lists already carry it.
type NodeRef struct {
	ID        string
	OwnerID   *string
	ProjectID *string
}

// NodePermissionsResolver answers GetEffectiveNodePermissions for many nodes of one user from data loaded
// once, so listing N nodes costs three queries instead of three or four per node.
type NodePermissionsResolver struct {
	userID  string
	active  bool
	admin   bool
	grants  map[string]*NodePermissionGrant // by node ID
	members map[string]*ProjectMembership   // by project ID
	limit   []string                        // API token scope; nil when unrestricted
}

// NodePermissionsResolver loads what the user's node permissions depend on: the user, their per-node grants
// and their project memberships.
func (s *RBACService) NodePermissionsResolver(ctx context.Context, userID string) (*NodePermissionsResolver, error) {
	r := &NodePermissionsResolver{userID: userID}
	if userID == "" || s == nil || s.repo == nil {
		return r, nil
	}
	u, err := s.repo.GetUserByID(ctx, userID)
	if err != nil {
		return nil, err
	}
	if u == nil || !u.IsActive {
		return r, nil
	}
	r.active = true
	r.admin = u.Role == RoleAdmin
	if limit, ok := tokenPermissions(ctx); ok && !slices.Contains(limit, PermWildcard) {
		r.limit = limit
	}
	if r.admin {
		return r, nil
	}

	grants, err := s.repo.ListUserNodePermissions(ctx, userID)
	if err != nil {
		return nil, err
	}
	r.grants = make(map[string]*NodePermissionGrant, len(grants))
	for _, g := range grants {
		r.grants[g.NodeID] = g
	}
	members, err := s.repo.ListUserProjects(userID)
	if err != nil {
		return nil, err
	}
	r.members = make(map[string]*ProjectMembership, len(members))
	for _, m := range members {
		r.members[m.ProjectID] = m
	}
	return r, nil
}

// Permissions returns what GetEffectiveNodePermissions would for the node, without querying.
func (r *NodePermissionsResolver) Permissions(n NodeRef) (rolePreset string, permissions []string, allowed bool) {
	rolePreset, permissions, allowed = r.userPermissions(n)
	if !allowed || r.limit == nil {
		return rolePreset, permissions, allowed
	}
	limited := intersectPermissions(permissions, r.limit)
	return NodePresetCustom, limited, len(limited) > 0
}

// userPermissions mirrors userNodePermissions: admin, owner, explicit grant, then project-wide access.
func (r *NodePermissionsResolver) userPermissions(n NodeRef) (string, []string, bool) {
	if !r.active || n.ID == "" {
		return "", nil, false
	}
	if r.admin {
		return NodePresetAdmin, []string{PermWildcard}, true
	}
	if n.OwnerID != nil && *n.OwnerID == r.userID {
		return NodePresetAdmin, []string{PermWildcard}, true
	}
	if g := r.grants[n.ID]; g != nil {
		_, norm := ResolveNodePermissions(g.RolePreset, g.Permissions)
		return g.RolePreset, norm, true
	}
	if n.ProjectID != nil && *n.ProjectID != "" {
		if pm := r.members[*n.ProjectID]; pm != nil && pm.AllNodes {
			_, norm := ResolveNodePermissions(pm.DefaultRole, pm.DefaultPermissions)
			return pm.DefaultRole, norm, true
		}
	}
	return "", nil, false
}
