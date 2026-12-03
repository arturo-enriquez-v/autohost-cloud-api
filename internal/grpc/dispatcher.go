// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package grpcserver

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"time"

	"github.com/arturo/autohost-cloud-api/internal/core/jobs"
	pb "github.com/arturo/autohost-cloud-api/internal/grpc/nodepb"
)

// SendToNode pushes a ServerMessage to a connected node.
// Returns an error if the node has no live gRPC Connect stream.
func (s *NodeAgentServer) SendToNode(nodeID string, msg *pb.ServerMessage) error {
	return s.registry.sendToNode(nodeID, msg)
}

// IsNodeConnected reports whether the node has an active gRPC Connect stream
// either locally in this process or tracked via Redis across the cluster.
func (s *NodeAgentServer) IsNodeConnected(nodeID string) bool {
	if s.registry != nil && s.registry.isConnected(nodeID) {
		return true
	}
	if s.redis != nil {
		val, err := s.redis.Exists(context.Background(), fmt.Sprintf("nodes:%s:online", nodeID)).Result()
		return err == nil && val > 0
	}
	return false
}

// DispatchJob builds a gRPC ServerMessage and pushes it to the connected node.
// Implements dispatcher.NodeDispatcher.
func (s *NodeAgentServer) DispatchJob(
	nodeID, jobID, commandName string,
	commandType jobs.CommandType,
) error {
	return s.DispatchJobWithParams(nodeID, jobID, commandName, commandType, "")
}

// DispatchJobWithParams is like DispatchJob but also sends a JSON-encoded
// params string that the agent passes to the command handler as payload.
func (s *NodeAgentServer) DispatchJobWithParams(
	nodeID, jobID, commandName string,
	commandType jobs.CommandType,
	params string,
) error {
	ct := pb.CommandType_COMMAND_TYPE_DEFAULT
	switch commandType {
	case jobs.CommandTypeCustom:
		ct = pb.CommandType_COMMAND_TYPE_CUSTOM
	case jobs.CommandTypeInstallApp:
		ct = pb.CommandType_COMMAND_TYPE_INSTALL_APP
	case jobs.CommandTypeSwarm:
		ct = pb.CommandType_COMMAND_TYPE_SWARM
	}
	msg := &pb.ServerMessage{
		Payload: &pb.ServerMessage_ExecuteJob{
			ExecuteJob: &pb.ExecuteJobPayload{
				JobId:       jobID,
				CommandName: commandName,
				CommandType: ct,
				Params:      params,
			},
		},
	}
	if s.registry != nil && s.registry.isConnected(nodeID) {
		if err := s.SendToNode(nodeID, msg); err != nil {
			return err
		}
		// Only the instance holding the stream records the delivery: resumePendingJobs relies on it.
		if s.jobSvc != nil {
			if err := s.jobSvc.MarkDispatched(jobID, time.Now()); err != nil {
				log.Printf("[ERROR] gRPC: mark job %s dispatched: %v", jobID, err)
			}
		}
		return nil
	}

	// If running in decoupled mode (REST API), dispatch job through Redis to the gRPC instance holding the node connection
	if s.redis != nil && s.IsNodeConnected(nodeID) {
		data, err := json.Marshal(map[string]any{
			"job_id":       jobID,
			"command_name": commandName,
			"command_type": string(commandType),
			"params":       params,
		})
		if err == nil {
			log.Printf("[gRPC Dispatcher] publishing job %s (%s) for node %s to Redis", jobID, commandName, nodeID)
			return s.redis.Publish(context.Background(), fmt.Sprintf("nodes:%s:jobs:cmd", nodeID), data).Err()
		}
	}

	return s.SendToNode(nodeID, msg)
}

// SubscribeToNodeLogs returns a channel that receives log entries from the
// given node and a cancel function the caller must invoke when done.
func (s *NodeAgentServer) SubscribeToNodeLogs(nodeID, unit string, lines int32) (<-chan *pb.LogEntryPayload, func()) {
	return s.logs.subscribe(nodeID, unit, lines)
}

// SubscribeToContainers returns a channel that receives ContainerListPayload
// snapshots from the given node and a cancel function the caller must invoke
// when done.  The first subscriber causes a StreamContainers command to be sent
// to the agent; the last unsubscribe sends StopContainers.
func (s *NodeAgentServer) SubscribeToContainers(nodeID string) (<-chan *pb.ContainerListPayload, func()) {
	return s.containerBroker.subscribe(nodeID)
}

// RefreshContainerStream re-sends a StreamContainers command to the agent,
// causing it to push a fresh container snapshot immediately.  This is used as
// a server-side backup for agents that do not send periodic snapshots on their
// own (i.e. older agent builds without the 15 s internal ticker).
func (s *NodeAgentServer) RefreshContainerStream(nodeID string) error {
	return s.containerBroker.startStream(nodeID)
}

// StartNodeLogStream sends a StreamLogs command to the agent so it starts
// sending LogEntry messages back. unit="" means all units.
func (s *NodeAgentServer) StartNodeLogStream(nodeID, unit string, lines int32) error {
	return s.logs.startStream(nodeID, unit, lines)
}

// StopNodeLogStream asks the agent to stop streaming logs.
func (s *NodeAgentServer) StopNodeLogStream(nodeID string) error {
	return s.logs.stopStream(nodeID)
}

// resumePendingJobs handles the jobs left pending for a node whose agent just connected (see
// jobs.PlanPendingOnReconnect): it sends the ones never delivered and fails the ones whose result was lost
// or that waited too long, through the same path as an agent's result so backups, apps and VMs follow.
func (s *NodeAgentServer) resumePendingJobs(nodeID string, connectedAt time.Time) {
	if s.jobSvc == nil {
		return
	}
	pending, err := s.jobSvc.FindPendingByNodeID(nodeID)
	if err != nil {
		log.Printf("[ERROR] gRPC: list pending jobs for node %s: %v", nodeID, err)
		return
	}
	plan := jobs.PlanPendingOnReconnect(pending, connectedAt)
	fail := func(list []*jobs.Job, msg string) {
		for _, j := range list {
			log.Printf("[gRPC] failing pending job %s (%s) on node %s: %s", j.ID, j.CommandName, nodeID, msg)
			s.handleJobResult(nodeID, &pb.JobResultPayload{JobId: j.ID, Status: pb.JobStatus_JOB_STATUS_FAILED, Error: msg})
		}
	}
	fail(plan.Lost, jobs.ErrMsgResultLost)
	fail(plan.Expired, jobs.ErrMsgExpired)
	for _, j := range plan.Send {
		if err := s.DispatchJobWithParams(nodeID, j.ID, j.CommandName, j.CommandType, j.Params); err != nil {
			log.Printf("[gRPC] re-dispatch pending job %s to node %s: %v", j.ID, nodeID, err)
		} else {
			log.Printf("[gRPC] re-dispatched pending job %s (%s) to reconnected node %s", j.ID, j.CommandName, nodeID)
		}
	}
}
