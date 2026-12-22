// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package jobs

import (
	"testing"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
)

func TestResolveUserJobPermission_Allowed(t *testing.T) {
	cases := []struct {
		name, params, perm string
	}{
		{"container.list", "", identity.PermContainersRead},
		{"container.restart.my-app", "", identity.PermContainersAction},
		{"container.remove.db_1", "", identity.PermContainersAction},
		{"container.logs.web", "", identity.PermContainersRead},
		{"caddy.status", "", identity.PermNetworkRead},
		{"swarm.info", "", identity.PermJobsRun},
		{"vm.list", "", identity.PermVMsRead},
		{"vm.start.ubuntu-1", "", identity.PermVMsAction},
		{"vm.destroy.ubuntu-1", "", identity.PermVMsManage},
		{"docker.install", "", identity.PermNodeUpdate},
		{"docker.networks.list", "", identity.PermContainersRead},
		{"app.start", `{"app_name":"nextcloud"}`, identity.PermContainersAction},
		{"app.remove", `{"app_name":"nextcloud"}`, identity.PermContainersDeploy},
		{"app.remove", `{"app_name":"nextcloud","delete_volumes":true}`, identity.PermContainersDeploy},
		{"app.remove", `{"app_name":"nextcloud","delete_volumes":false}`, identity.PermContainersDeploy},
		{"backup-db", "", identity.PermJobsRun},
		{"cleanup_logs", "{}", identity.PermJobsRun},
	}
	for _, tc := range cases {
		got, err := ResolveUserJobPermission(tc.name, tc.params)
		if err != nil || got != tc.perm {
			t.Errorf("%s(%q) = %q, %v; want %q", tc.name, tc.params, got, err, tc.perm)
		}
	}
}

func TestResolveUserJobPermission_Rejected(t *testing.T) {
	cases := []struct{ name, params string }{
		// Privileged built-ins that need validated params must use their dedicated endpoints.
		{"swarm.join", `{"manager_addr":"evil:2377","token":"x"}`},
		{"swarm.join", ""},
		{"swarm.leave", ""},
		{"swarm.init", ""},
		{"swarm.service.deploy", `{"image":"evil"}`},
		{"docker.volume.restore", `{"volumes":["/"]}`},
		{"docker.volume.backup", ""},
		{"docker.pg.backup", `{"pg_user":"x; id"}`},
		{"caddy.upsert-route", `{"domain":"x"}`},
		// The node's Cloudflare Tunnel only changes through /v1/nodes/{nodeId}/cloudflare-tunnel.
		{"cloudflare.apply", `{"routes":[]}`},
		{"cloudflare.disconnect", ""},
		{"cloudflare.login", ""},
		{"script.exec", `{"script_path":"/tmp/x.sh"}`},
		{"marketplace.install", `{"params":"x"}`},
		{"vm.create", `{"name":"x"}`},
		// Params are never accepted outside app.*
		{"container.list", `{"x":1}`},
		{"backup-db", `{"script_path":"/etc/x"}`},
		// Malformed names / smuggling attempts.
		{"container.restart.a;b", ""},
		{"container.exec.web", ""},
		{"vm.start.a.b", ""},
		{"../../bin/sh", ""},
		{"", ""},
		{"x y", ""},
		{"app.start", ""},
		{"app.start", `{"app_name":"../x"}`},
		{"app.start", `{"app_name":"ok","extra":1}`},
		{"app.start", `{"app_name":"ok","delete_volumes":true}`},
		{"app.remove", `{"app_name":"ok","delete_volumes":"yes"}`},
		{"app.remove", `{"delete_volumes":true}`},
		{"app.remove", `{"app_name":"ok","delete_volumes":true,"extra":1}`},
		{"app.unknown", `{"app_name":"ok"}`},
		// App migrations only run through POST /v1/nodes/{nodeId}/migrations: app.import installs an archive.
		{"app.export", `{"app_name":"ok"}`},
		{"app.import", `{"app_name":"ok"}`},
		// Database replication only runs through /v1/db-replication/groups: these read databases, change
		// who may connect to them and copy them to other nodes.
		{"db.inspect", `{"container":"postgres"}`},
		{"db.replica.check", ""},
		{"db.replication.prepare", `{"container":"postgres"}`},
		{"db.replica.create", `{"container":"postgres"}`},
		{"db.replication.status", ""},
		{"db.replica.promote", ""},
		{"db.replication.cleanup", ""},
		{"db.replication.async", ""},
		{"db.replica.remove", ""},
		{"db.switchover.stop", ""},
		{"db.switchover.promote", ""},
		{"db.switchover.follow", ""},
		{"db.switchover.restart", ""},
		// A proxy forwards a network's connections to a database: only through the cluster's access points.
		{"db.proxy.apply", ""},
		{"db.proxy.remove", ""},
		{"docker.networks.list", `{"x":1}`},
	}
	for _, tc := range cases {
		if perm, err := ResolveUserJobPermission(tc.name, tc.params); err == nil {
			t.Errorf("%s(%q) should be rejected, got perm %q", tc.name, tc.params, perm)
		}
	}
}
