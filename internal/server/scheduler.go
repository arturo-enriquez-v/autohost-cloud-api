// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package server

import (
	"context"
	"log"

	"github.com/arturo/autohost-cloud-api/internal/scheduler"
	"go.uber.org/fx"
)

func StartScheduler(lc fx.Lifecycle, sched *scheduler.Scheduler) {
	var cancel context.CancelFunc

	lc.Append(fx.Hook{
		OnStart: func(ctx context.Context) error {
			var schedCtx context.Context
			schedCtx, cancel = context.WithCancel(context.Background())

			log.Println("Iniciando Scheduler en segundo plano...")
			go sched.Start(schedCtx)
			return nil
		},
		OnStop: func(ctx context.Context) error {
			log.Println("Deteniendo Scheduler...")
			if cancel != nil {
				cancel()
			}
			return nil
		},
	})
}

func StartReportScheduler(lc fx.Lifecycle, sched *scheduler.ReportScheduler) {
	var cancel context.CancelFunc

	lc.Append(fx.Hook{
		OnStart: func(ctx context.Context) error {
			var schedCtx context.Context
			schedCtx, cancel = context.WithCancel(context.Background())

			log.Println("Iniciando ReportScheduler en segundo plano...")
			go sched.Start(schedCtx)
			return nil
		},
		OnStop: func(ctx context.Context) error {
			log.Println("Deteniendo ReportScheduler...")
			if cancel != nil {
				cancel()
			}
			return nil
		},
	})
}

func StartCleanupScheduler(lc fx.Lifecycle, sched *scheduler.CleanupScheduler) {
	var cancel context.CancelFunc

	lc.Append(fx.Hook{
		OnStart: func(ctx context.Context) error {
			var schedCtx context.Context
			schedCtx, cancel = context.WithCancel(context.Background())

			log.Println("Iniciando CleanupScheduler en segundo plano...")
			go sched.Start(schedCtx)
			return nil
		},
		OnStop: func(ctx context.Context) error {
			log.Println("Deteniendo CleanupScheduler...")
			if cancel != nil {
				cancel()
			}
			return nil
		},
	})
}

func StartAutoscalerScheduler(lc fx.Lifecycle, sched *scheduler.AutoscalerScheduler) {
	var cancel context.CancelFunc

	lc.Append(fx.Hook{
		OnStart: func(ctx context.Context) error {
			var schedCtx context.Context
			schedCtx, cancel = context.WithCancel(context.Background())

			log.Println("Iniciando AutoscalerScheduler en segundo plano...")
			go sched.Start(schedCtx)
			return nil
		},
		OnStop: func(ctx context.Context) error {
			log.Println("Deteniendo AutoscalerScheduler...")
			if cancel != nil {
				cancel()
			}
			return nil
		},
	})
}

func StartBackupScheduler(lc fx.Lifecycle, sched *scheduler.BackupScheduler) {
	var cancel context.CancelFunc

	lc.Append(fx.Hook{
		OnStart: func(ctx context.Context) error {
			var schedCtx context.Context
			schedCtx, cancel = context.WithCancel(context.Background())
			go sched.Start(schedCtx)
			return nil
		},
		OnStop: func(ctx context.Context) error {
			if cancel != nil {
				cancel()
			}
			return nil
		},
	})
}
