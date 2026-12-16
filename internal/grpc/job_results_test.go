// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package grpcserver

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/arturo/autohost-cloud-api/internal/core/apps"
	"github.com/arturo/autohost-cloud-api/internal/core/infra"
	"github.com/arturo/autohost-cloud-api/internal/core/jobs"
	"github.com/arturo/autohost-cloud-api/internal/events"
	pb "github.com/arturo/autohost-cloud-api/internal/grpc/nodepb"
)

// fakeJobRepo holds jobs by ID and records status updates and deliveries.
type fakeJobRepo struct {
	jobs       map[string]*jobs.Job
	updated    map[string]jobs.JobStatus
	dispatched map[string]time.Time
}

func (r *fakeJobRepo) Create(j *jobs.Job) (*jobs.Job, error) { return j, nil }
func (r *fakeJobRepo) FindByID(id string) (*jobs.Job, error) {
	if j, ok := r.jobs[id]; ok {
		return j, nil
	}
	return nil, jobs.ErrJobNotFound
}
func (r *fakeJobRepo) FindByNodeID(string) ([]*jobs.Job, error) { return nil, nil }
func (r *fakeJobRepo) FindPendingByNodeID(nodeID string) ([]*jobs.Job, error) {
	var out []*jobs.Job
	for _, j := range r.jobs {
		if j.NodeID == nodeID && j.Status == jobs.StatusPending {
			out = append(out, j)
		}
	}
	return out, nil
}
func (r *fakeJobRepo) MarkDispatched(id string, at time.Time) error {
	if r.dispatched != nil {
		r.dispatched[id] = at
	}
	return nil
}
func (r *fakeJobRepo) UpdateStatus(id string, status jobs.JobStatus, _, _ string) error {
	r.updated[id] = status
	return nil
}

// fakeVMRepo holds VMs by ID.
type fakeVMRepo struct{ vms map[string]*infra.VM }

func (r *fakeVMRepo) GetByID(_ context.Context, id string) (*infra.VM, error) {
	if v, ok := r.vms[id]; ok {
		return v, nil
	}
	return nil, infra.ErrNotFound
}
func (r *fakeVMRepo) GetByHostAndName(_ context.Context, host, name string) (*infra.VM, error) {
	for _, v := range r.vms {
		if v.HostNodeID == host && v.Name == name {
			return v, nil
		}
	}
	return nil, infra.ErrNotFound
}
func (r *fakeVMRepo) Update(_ context.Context, v *infra.VM) (*infra.VM, error) {
	r.vms[v.ID] = v
	return v, nil
}
func (r *fakeVMRepo) Create(context.Context, *infra.VM) (*infra.VM, error)     { return nil, nil }
func (r *fakeVMRepo) ListByHost(context.Context, string) ([]*infra.VM, error)  { return nil, nil }
func (r *fakeVMRepo) ListByOwner(context.Context, string) ([]*infra.VM, error) { return nil, nil }
func (r *fakeVMRepo) Delete(context.Context, string) error                     { return nil }
func (r *fakeVMRepo) LinkNodeByHostname(context.Context, string, string, string, string) error {
	return nil
}

func newJobResultServer(js ...*jobs.Job) (*NodeAgentServer, *fakeJobRepo, *fakeVMRepo) {
	jr := &fakeJobRepo{jobs: map[string]*jobs.Job{}, updated: map[string]jobs.JobStatus{}}
	for _, j := range js {
		jr.jobs[j.ID] = j
	}
	vr := &fakeVMRepo{vms: map[string]*infra.VM{}}
	return &NodeAgentServer{jobSvc: jobs.NewJobService(jr), vmRepo: vr}, jr, vr
}

func result(jobID string, status pb.JobStatus, errMsg string) *pb.JobResultPayload {
	return &pb.JobResultPayload{JobId: jobID, Status: status, Error: errMsg}
}

// A node may only report results for jobs dispatched to itself.
func TestHandleJobResult_RejectsOtherNodesJobs(t *testing.T) {
	s, jr, _ := newJobResultServer(&jobs.Job{ID: "job-1", NodeID: "node-a", CommandName: "container.list"})

	s.handleJobResult("node-b", result("job-1", pb.JobStatus_JOB_STATUS_COMPLETED, ""))
	if _, ok := jr.updated["job-1"]; ok {
		t.Fatal("node-b updated a job dispatched to node-a")
	}
	s.handleJobResult("node-b", result("job-missing", pb.JobStatus_JOB_STATUS_COMPLETED, ""))
	if len(jr.updated) != 0 {
		t.Fatal("an unknown job was updated")
	}

	s.handleJobResult("node-a", result("job-1", pb.JobStatus_JOB_STATUS_COMPLETED, ""))
	if jr.updated["job-1"] != jobs.StatusCompleted {
		t.Errorf("job status = %q, want completed", jr.updated["job-1"])
	}
}

func TestHandleJobResult_SyncsVMs(t *testing.T) {
	guestNode := "guest-node"
	tests := []struct {
		name       string
		job        *jobs.Job
		status     pb.JobStatus
		errMsg     string
		vm         infra.VM
		wantStatus string
		wantErrMsg string
	}{
		{
			name:       "vm.create failed",
			job:        &jobs.Job{ID: "j", NodeID: "host", CommandName: "vm.create", Params: `{"vm_id":"vm-1"}`},
			status:     pb.JobStatus_JOB_STATUS_FAILED,
			errMsg:     "no space left",
			vm:         infra.VM{ID: "vm-1", HostNodeID: "host", Name: "web", Status: string(infra.StatusCreating)},
			wantStatus: string(infra.StatusError),
			wantErrMsg: "no space left",
		},
		{
			name:       "vm.create succeeded moves to provisioning and clears error",
			job:        &jobs.Job{ID: "j", NodeID: "host", CommandName: "vm.create", Params: `{"vm_id":"vm-1"}`},
			status:     pb.JobStatus_JOB_STATUS_COMPLETED,
			vm:         infra.VM{ID: "vm-1", HostNodeID: "host", Name: "web", Status: string(infra.StatusCreating), ErrorMessage: "old"},
			wantStatus: string(infra.StatusProvisioning),
		},
		{
			name:       "vm.create succeeded after the guest already enrolled keeps running",
			job:        &jobs.Job{ID: "j", NodeID: "host", CommandName: "vm.create", Params: `{"vm_id":"vm-1"}`},
			status:     pb.JobStatus_JOB_STATUS_COMPLETED,
			vm:         infra.VM{ID: "vm-1", HostNodeID: "host", Name: "web", Status: string(infra.StatusRunning), NodeID: &guestNode},
			wantStatus: string(infra.StatusRunning),
		},
		{
			name:       "vm.start succeeded",
			job:        &jobs.Job{ID: "j", NodeID: "host", CommandName: "vm.start.web"},
			status:     pb.JobStatus_JOB_STATUS_COMPLETED,
			vm:         infra.VM{ID: "vm-1", HostNodeID: "host", Name: "web", Status: string(infra.StatusStarting)},
			wantStatus: string(infra.StatusRunning),
		},
		{
			name:       "vm.start failed",
			job:        &jobs.Job{ID: "j", NodeID: "host", CommandName: "vm.start.web"},
			status:     pb.JobStatus_JOB_STATUS_FAILED,
			errMsg:     "domain not found",
			vm:         infra.VM{ID: "vm-1", HostNodeID: "host", Name: "web", Status: string(infra.StatusStarting)},
			wantStatus: string(infra.StatusStopped),
			wantErrMsg: "domain not found",
		},
		{
			name:       "vm.stop failed",
			job:        &jobs.Job{ID: "j", NodeID: "host", CommandName: "vm.stop.web"},
			status:     pb.JobStatus_JOB_STATUS_FAILED,
			errMsg:     "timeout",
			vm:         infra.VM{ID: "vm-1", HostNodeID: "host", Name: "web", Status: string(infra.StatusStopping)},
			wantStatus: string(infra.StatusRunning),
			wantErrMsg: "timeout",
		},
		{
			name:       "vm.stop succeeded",
			job:        &jobs.Job{ID: "j", NodeID: "host", CommandName: "vm.stop.web"},
			status:     pb.JobStatus_JOB_STATUS_COMPLETED,
			vm:         infra.VM{ID: "vm-1", HostNodeID: "host", Name: "web", Status: string(infra.StatusStopping)},
			wantStatus: string(infra.StatusStopped),
		},
		{
			name:       "other jobs leave VMs alone",
			job:        &jobs.Job{ID: "j", NodeID: "host", CommandName: "container.restart.web"},
			status:     pb.JobStatus_JOB_STATUS_FAILED,
			errMsg:     "boom",
			vm:         infra.VM{ID: "vm-1", HostNodeID: "host", Name: "web", Status: string(infra.StatusRunning)},
			wantStatus: string(infra.StatusRunning),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _, vr := newJobResultServer(tt.job)
			vm := tt.vm
			vr.vms[vm.ID] = &vm

			s.handleJobResult("host", result("j", tt.status, tt.errMsg))

			got := vr.vms["vm-1"]
			if got.Status != tt.wantStatus || got.ErrorMessage != tt.wantErrMsg {
				t.Errorf("vm = {status %q, error %q}, want {status %q, error %q}", got.Status, got.ErrorMessage, tt.wantStatus, tt.wantErrMsg)
			}
		})
	}
}

// A job result reaches the panel's event stream, without its output or error.
func TestHandleJobResult_PublishesEvent(t *testing.T) {
	s, _, _ := newJobResultServer(&jobs.Job{ID: "job-1", NodeID: "node-a", CommandName: "marketplace.install", CommandType: jobs.CommandTypeInstallApp})
	s.events = events.NewBus(nil)
	ch, cancel := s.events.Subscribe(context.Background())
	defer cancel()

	s.handleJobResult("node-a", result("job-1", pb.JobStatus_JOB_STATUS_FAILED, "secret details"))

	select {
	case e := <-ch:
		want := events.Event{Type: events.TypeJobUpdated, NodeID: "node-a", Data: map[string]any{
			"job_id": "job-1", "status": "failed", "command_type": "install_app",
		}}
		if !reflect.DeepEqual(e, want) {
			t.Errorf("event = %+v, want %+v", e, want)
		}
	case <-time.After(time.Second):
		t.Fatal("no event published")
	}
}

// fakeMarketplaceRepo records the apps forgotten after app.remove.
type fakeMarketplaceRepo struct {
	apps.MarketplaceRepository
	deleted []string
}

func (r *fakeMarketplaceRepo) FindByJobID(string) (*apps.MarketplaceApp, error) {
	return nil, apps.ErrAppNotFound
}
func (r *fakeMarketplaceRepo) DeleteByNodeAndName(nodeID, appName string) error {
	r.deleted = append(r.deleted, nodeID+"/"+appName)
	return nil
}

// A removed app no longer shows as installed on its node; a failed removal keeps it.
func TestHandleJobResult_ForgetsRemovedApps(t *testing.T) {
	s, _, _ := newJobResultServer(
		&jobs.Job{ID: "rm-ok", NodeID: "node-a", CommandName: "app.remove", Params: `{"app_name":"joplin"}`},
		&jobs.Job{ID: "rm-failed", NodeID: "node-a", CommandName: "app.remove", Params: `{"app_name":"wiki"}`},
		&jobs.Job{ID: "stop", NodeID: "node-a", CommandName: "app.stop", Params: `{"app_name":"joplin"}`},
		&jobs.Job{ID: "rm-noname", NodeID: "node-a", CommandName: "app.remove", Params: `{}`},
	)
	mr := &fakeMarketplaceRepo{}
	s.marketplaceRepo = mr

	s.handleJobResult("node-a", result("rm-ok", pb.JobStatus_JOB_STATUS_COMPLETED, ""))
	s.handleJobResult("node-a", result("rm-failed", pb.JobStatus_JOB_STATUS_FAILED, "compose down failed"))
	s.handleJobResult("node-a", result("stop", pb.JobStatus_JOB_STATUS_COMPLETED, ""))
	s.handleJobResult("node-a", result("rm-noname", pb.JobStatus_JOB_STATUS_COMPLETED, ""))

	if !reflect.DeepEqual(mr.deleted, []string{"node-a/joplin"}) {
		t.Fatalf("forgotten apps = %v, want only node-a/joplin", mr.deleted)
	}
}
