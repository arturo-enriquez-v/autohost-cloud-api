// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package events

import (
	"context"
	"testing"
	"time"
)

func TestInMemoryBus(t *testing.T) {
	b := NewBus(nil)
	ctx, cancelCtx := context.WithCancel(context.Background())
	defer cancelCtx()
	ch1, cancel1 := b.Subscribe(ctx)
	ch2, _ := b.Subscribe(ctx)

	b.Publish(Event{Type: TypeNodeStatus, NodeID: "n1", Data: map[string]any{"status": "online"}})
	for i, ch := range []<-chan Event{ch1, ch2} {
		select {
		case e := <-ch:
			if e.Type != TypeNodeStatus || e.NodeID != "n1" || e.Data["status"] != "online" {
				t.Errorf("subscriber %d got %+v", i, e)
			}
		case <-time.After(time.Second):
			t.Fatalf("subscriber %d got nothing", i)
		}
	}

	cancel1()
	b.Publish(Event{Type: TypeJobUpdated, NodeID: "n1"})
	select {
	case e := <-ch1:
		t.Errorf("cancelled subscriber got %+v", e)
	case <-ch2:
	case <-time.After(time.Second):
		t.Fatal("remaining subscriber got nothing")
	}

	// Events without a type or node are dropped; a nil bus is a no-op.
	b.Publish(Event{NodeID: "n1"})
	var nilBus *Bus
	nilBus.Publish(Event{Type: TypeNodeStatus, NodeID: "n1"})
	select {
	case e := <-ch2:
		t.Errorf("unexpected event %+v", e)
	case <-time.After(50 * time.Millisecond):
	}
}

// A slow subscriber must never block the publisher.
func TestInMemoryBusDoesNotBlock(t *testing.T) {
	b := NewBus(nil)
	_, cancel := b.Subscribe(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		for i := 0; i < subscriberBuffer*3; i++ {
			b.Publish(Event{Type: TypeJobUpdated, NodeID: "n"})
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("publish blocked on a full subscriber")
	}
}
