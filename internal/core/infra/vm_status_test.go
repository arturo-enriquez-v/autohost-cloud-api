// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package infra

import (
	"context"
	"testing"
	"time"
)

type memVMRepo struct {
	VMRepository
	vms map[string]*VM
	now func() time.Time
}

func (r *memVMRepo) GetByID(_ context.Context, id string) (*VM, error) {
	v, ok := r.vms[id]
	if !ok {
		return nil, ErrVMNotFound
	}
	cp := *v
	return &cp, nil
}
func (r *memVMRepo) Update(_ context.Context, v *VM) (*VM, error) {
	cp := *v
	cp.UpdatedAt = r.now()
	r.vms[v.ID] = &cp
	out := cp
	return &out, nil
}

// Actions no longer claim the final status before the host confirms it: start/stop leave the VM starting
// or stopping, and the job result (syncVM) sets running/stopped.
func TestActionVMSetsTransitionalStatus(t *testing.T) {
	now := time.Now()
	repo := &memVMRepo{now: func() time.Time { return now }, vms: map[string]*VM{
		"a": {ID: "a", OwnerID: "u", Name: "a", Status: string(StatusStopped)},
		"b": {ID: "b", OwnerID: "u", Name: "b", Status: string(StatusRunning)},
		"c": {ID: "c", OwnerID: "u", Name: "c", Status: string(StatusRunning)},
	}}
	s := &VMService{repo: repo, now: repo.now}
	ctx := context.Background()
	for id, action := range map[string]string{"a": "start", "b": "stop", "c": "reboot"} {
		if err := s.ActionVM(ctx, id, "u", action); err != nil {
			t.Fatalf("%s %s: %v", action, id, err)
		}
	}
	for id, want := range map[string]VMStatus{"a": StatusStarting, "b": StatusStopping, "c": StatusRunning} {
		if got := repo.vms[id].Status; got != string(want) {
			t.Errorf("vm %s status %q, want %q", id, got, want)
		}
	}
}

// A VM whose guest never enrolls stops showing as provisioning after ProvisioningTimeout.
func TestProvisioningVMExpires(t *testing.T) {
	now := time.Now()
	repo := &memVMRepo{now: func() time.Time { return now }, vms: map[string]*VM{
		"old":   {ID: "old", OwnerID: "u", Status: string(StatusProvisioning), UpdatedAt: now.Add(-ProvisioningTimeout - time.Minute)},
		"fresh": {ID: "fresh", OwnerID: "u", Status: string(StatusProvisioning), UpdatedAt: now.Add(-time.Minute)},
	}}
	s := &VMService{repo: repo, now: repo.now}

	old, err := s.GetByID(context.Background(), "old", "u")
	if err != nil {
		t.Fatal(err)
	}
	if old.Status != string(StatusError) || old.ErrorMessage != ErrMsgEnrollTimeout || repo.vms["old"].Status != string(StatusError) {
		t.Errorf("old VM = %q %q, want error with the enroll timeout message", old.Status, old.ErrorMessage)
	}
	fresh, _ := s.GetByIDUnchecked(context.Background(), "fresh")
	if fresh.Status != string(StatusProvisioning) {
		t.Errorf("fresh VM status %q, want provisioning", fresh.Status)
	}
}
