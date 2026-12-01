// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package platform

import (
	"context"
	"fmt"

	"github.com/redis/go-redis/v9"
)

// ContainerStreamChannel is the Redis channel the gRPC instance publishes a node's container snapshots to;
// commands for the agent ("start", "stop") go to the same name with ":cmd".
func ContainerStreamChannel(nodeID string) string {
	return fmt.Sprintf("nodes:%s:containers", nodeID)
}

// StreamHasListeners reports whether anyone (a browser tab, a one-off snapshot request) is still subscribed
// to channel. On error it answers true: keeping a stream running costs little, stopping it under someone
// leaves them without updates.
func StreamHasListeners(ctx context.Context, rdb *redis.Client, channel string) bool {
	subs, err := rdb.PubSubNumSub(ctx, channel).Result()
	if err != nil {
		return true
	}
	return subs[channel] > 0
}
