// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/arturo/autohost-cloud-api/internal/platform"
)

// TestContainerStreamStopsOnlyWhenIdle runs against a real Redis (AUTOHOST_REDIS_INTEGRATION=1 and
// REDIS_ADDR): closing one of two tabs must not stop the node's stream; closing the last one must.
func TestContainerStreamStopsOnlyWhenIdle(t *testing.T) {
	addr := os.Getenv("REDIS_ADDR")
	if os.Getenv("AUTOHOST_REDIS_INTEGRATION") != "1" || addr == "" {
		t.Skip("set AUTOHOST_REDIS_INTEGRATION=1 and REDIS_ADDR to run")
	}
	ctx := context.Background()
	rdb := redis.NewClient(&redis.Options{Addr: addr})
	defer rdb.Close()

	nodeID := "test-" + uuid.NewString()
	channel := platform.ContainerStreamChannel(nodeID)

	cmds := rdb.Subscribe(ctx, channel+":cmd")
	defer cmds.Close()
	if _, err := cmds.Receive(ctx); err != nil {
		t.Fatal(err)
	}
	stops := make(chan string, 4)
	go func() {
		for msg := range cmds.Channel() {
			stops <- msg.Payload
		}
	}()

	subscribe := func() *redis.PubSub {
		ps := rdb.Subscribe(ctx, channel)
		if _, err := ps.Receive(ctx); err != nil {
			t.Fatal(err)
		}
		return ps
	}
	tabA, tabB := subscribe(), subscribe()

	stopContainerStreamIfIdle(rdb, tabA, nodeID)
	select {
	case got := <-stops:
		t.Fatalf("closing one of two tabs published %q", got)
	case <-time.After(300 * time.Millisecond):
	}
	if !platform.StreamHasListeners(ctx, rdb, channel) {
		t.Fatal("the other tab is no longer counted as a listener")
	}

	stopContainerStreamIfIdle(rdb, tabB, nodeID)
	select {
	case got := <-stops:
		if got != "stop" {
			t.Fatalf("published %q, want stop", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("closing the last tab did not stop the stream")
	}
}
