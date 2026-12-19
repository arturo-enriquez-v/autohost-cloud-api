// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package jobs

import "time"

// MaxPendingWait is how long a job waits for its node to come online. After that it is not run: a command
// or install that shows up a day late is more surprising than useful.
const MaxPendingWait = 24 * time.Hour

// Error messages of the jobs that PlanPendingOnReconnect does not send.
const (
	ErrMsgResultLost = "the connection to the node was lost after the job was sent; its result is unknown"
	ErrMsgExpired    = "the node was offline for more than 24 hours; the job was not run"
)

// ReconnectPlan says what to do with a node's pending jobs when its agent connects.
type ReconnectPlan struct {
	Send    []*Job // never delivered (or safe to deliver again): send them now
	Lost    []*Job // delivered on an earlier connection: the agent cancelled them, mark as failed
	Expired []*Job // waited too long for the node: mark as failed without running them
}

// PlanPendingOnReconnect sorts the pending jobs of a node whose agent connected at connectedAt. The agent
// runs jobs under the stream's context and sends results on it, so a job delivered on an earlier
// connection never reports back; sending it again could run it twice, so it is failed instead. App
// installs are the exception: they are idempotent and were always re-sent. Jobs delivered on this
// connection (dispatched at or after connectedAt) are left alone: they are running.
func PlanPendingOnReconnect(pending []*Job, connectedAt time.Time) ReconnectPlan {
	var plan ReconnectPlan
	for _, j := range pending {
		switch {
		case j.DispatchedAt != nil && !j.DispatchedAt.Before(connectedAt):
			// sent on this connection
		case j.DispatchedAt != nil && j.CommandType != CommandTypeInstallApp:
			plan.Lost = append(plan.Lost, j)
		case connectedAt.Sub(j.CreatedAt) > MaxPendingWait:
			plan.Expired = append(plan.Expired, j)
		default:
			plan.Send = append(plan.Send, j)
		}
	}
	return plan
}
