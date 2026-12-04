// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package identity

import (
	"context"
	"reflect"
	"testing"
)

// The batch resolver must give exactly what the per-node check gives, for every kind of access.
func TestNodePermissionsResolverMatchesPerNodeCheck(t *testing.T) {
	repo := newMockRBACRepo()
	str := func(s string) *string { return &s }
	repo.users["admin"] = &User{ID: "admin", Role: RoleAdmin, IsActive: true}
	repo.users["member"] = &User{ID: "member", Role: RoleMember, IsActive: true}
	repo.users["inactive"] = &User{ID: "inactive", Role: RoleMember, IsActive: false}

	nodes := []NodeRef{
		{ID: "n-own", OwnerID: str("member")},
		{ID: "n-grant", OwnerID: str("other")},
		{ID: "n-proj-all", OwnerID: str("other"), ProjectID: str("p-all")},
		{ID: "n-proj-some", OwnerID: str("other"), ProjectID: str("p-some")},
		{ID: "n-grant-in-proj", OwnerID: str("other"), ProjectID: str("p-all")},
		{ID: "n-foreign", OwnerID: str("other")},
		{ID: "n-orphan"},
	}
	for _, n := range nodes {
		repo.nodeOwners[n.ID] = n.OwnerID
		repo.nodeProjects[n.ID] = n.ProjectID
	}
	repo.nodePerms["member:n-grant"] = &NodePermissionGrant{UserID: "member", NodeID: "n-grant", RolePreset: NodePresetViewer}
	repo.nodePerms["member:n-grant-in-proj"] = &NodePermissionGrant{
		UserID: "member", NodeID: "n-grant-in-proj", RolePreset: NodePresetCustom,
		Permissions: []string{PermNodeRead, PermFilesRead},
	}
	repo.projects["member:p-all"] = &ProjectMembership{ProjectID: "p-all", UserID: "member", AllNodes: true, DefaultRole: NodePresetOperator}
	repo.projects["member:p-some"] = &ProjectMembership{ProjectID: "p-some", UserID: "member", AllNodes: false, DefaultRole: NodePresetOperator}

	svc := NewRBACService(repo)
	contexts := map[string]context.Context{
		"session":       context.Background(),
		"limited token": WithTokenPermissions(context.Background(), []string{PermNodeRead, PermFilesRead}),
		"full token":    WithTokenPermissions(context.Background(), []string{PermWildcard}),
	}
	for ctxName, ctx := range contexts {
		for _, user := range []string{"admin", "member", "inactive", "missing"} {
			res, err := svc.NodePermissionsResolver(ctx, user)
			if err != nil {
				t.Fatalf("%s/%s: %v", ctxName, user, err)
			}
			for _, n := range nodes {
				wantPreset, wantPerms, wantAllowed, err := svc.GetEffectiveNodePermissions(ctx, user, n.ID)
				if err != nil {
					t.Fatal(err)
				}
				preset, perms, allowed := res.Permissions(n)
				if preset != wantPreset || allowed != wantAllowed || !reflect.DeepEqual(perms, wantPerms) {
					t.Errorf("%s/%s/%s: got (%q, %v, %v), want (%q, %v, %v)",
						ctxName, user, n.ID, preset, perms, allowed, wantPreset, wantPerms, wantAllowed)
				}
			}
		}
	}
}
