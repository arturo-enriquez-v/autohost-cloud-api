// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package infra

import (
	"context"
	"errors"
	"testing"
)

type autoscaleRepo struct {
	ClusterRepository
	saved *AutoscalePolicy
}

func (r *autoscaleRepo) UpsertAutoscalePolicy(_ context.Context, p *AutoscalePolicy) (*AutoscalePolicy, error) {
	r.saved = p
	return p, nil
}

// The autoscaler treats anything but "ram" as CPU, so a typo used to scale on CPU silently.
func TestConfigureAutoscalingValidatesMetric(t *testing.T) {
	for in, want := range map[string]string{"": "cpu", "cpu": "cpu", " RAM ": "ram"} {
		repo := &autoscaleRepo{}
		m := &ClusterManager{repo: repo}
		if _, err := m.ConfigureAutoscaling(context.Background(), "svc", &AutoscalePolicy{MetricType: in}); err != nil {
			t.Fatalf("metric %q: %v", in, err)
		}
		if repo.saved.MetricType != want {
			t.Errorf("metric %q saved as %q, want %q", in, repo.saved.MetricType, want)
		}
	}
	repo := &autoscaleRepo{}
	m := &ClusterManager{repo: repo}
	if _, err := m.ConfigureAutoscaling(context.Background(), "svc", &AutoscalePolicy{MetricType: "memory"}); !errors.Is(err, ErrInvalidClusterData) || repo.saved != nil {
		t.Fatalf("metric memory: err %v, saved %v", err, repo.saved)
	}
}
