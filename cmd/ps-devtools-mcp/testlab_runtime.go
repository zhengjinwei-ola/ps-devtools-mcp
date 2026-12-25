package main

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"sync/atomic"
	"time"

	"github.com/olaola-chat/ps-devtools-mcp/internal/adminconsole"
	"github.com/olaola-chat/ps-devtools-mcp/internal/appconfig"
	"github.com/olaola-chat/ps-devtools-mcp/internal/mcpserver"
	"github.com/olaola-chat/ps-devtools-mcp/internal/runtimeconfig"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testbot"
	"github.com/olaola-chat/ps-devtools-mcp/internal/testlab"
)

type labRuntime struct {
	store    *testlab.Store
	stateDir func() (string, error)
	bind     func([]byte) error
	require  func(bool)
	started  chan struct{}
	current  atomic.Pointer[adminconsole.TestLabStatus]

	// Only the runtime configuration poller changes these fields.
	recovered bool
	bound     bool
}

func wireLab(db *sql.DB, services *mcpserver.Services, config appconfig.Config) *labRuntime {
	r := &labRuntime{stateDir: testlab.ServiceStateDir, started: make(chan struct{})}
	mobile := services.TestBotMobileRun
	if mobile == nil {
		return r
	}
	r.store = testlab.NewStore(db)
	r.store.SetPolicy(testlab.Policy{})
	if sampler, ok := services.UserSnapshot.(testlab.BotSampler); ok {
		r.store.ConfigureBotSampler(sampler)
	}
	mobile.ConfigureLabQuota(r.store)
	fixed, hasFixed := services.TestBot.(*testbot.Service)
	if hasFixed {
		fixed.ConfigureLabQuota(r.store)
	}
	r.bind = func(key []byte) error {
		var area, number string
		if hasFixed {
			area, number = config.TestBotArea, config.TestBotMobile
		}
		if err := mobile.ConfigureLab(r.store, key, area, number); err != nil {
			return err
		}
		if hasFixed {
			fixed.ConfigureLab(r.store, key)
		}
		return nil
	}
	r.require = func(required bool) {
		if required {
			mobile.ConfigureLabUnavailable()
			if hasFixed {
				fixed.ConfigureLab(nil, nil)
			}
			return
		}
		mobile.ClearLabRequirement()
		if hasFixed {
			fixed.ClearLabRequirement()
		}
	}
	services.TestLab = r.store
	services.TestLabEnabled = true
	services.TestLabReady = r.ready
	return r
}

func (r *labRuntime) status() adminconsole.TestLabStatus {
	if status := r.current.Load(); status != nil {
		return *status
	}
	return adminconsole.TestLabStatus{State: "disabled", Settings: runtimeconfig.BaselineSettings().TestLab}
}

func (r *labRuntime) ready() bool { return r.status().Available }

func (r *labRuntime) apply(ctx context.Context, settings runtimeconfig.TestLabSettings) {
	status := adminconsole.TestLabStatus{State: "disabled", Settings: settings}
	if r.store == nil {
		if settings.Enabled {
			status.State = "unavailable"
		}
		r.current.Store(&status)
		return
	}

	var err error
	var guard bool
	switch {
	case r.bound:
		err = r.store.CheckTables(ctx)
	case settings.Enabled:
		err = r.prepare(ctx)
	default:
		err = r.store.CheckTables(ctx)
		if err == nil {
			var history bool
			history, err = r.store.HasHistory(ctx)
			if history && err == nil {
				err = r.prepare(ctx)
			}
		}
		guard = err != nil && !errors.Is(err, testlab.ErrLabNotMigrated)
	}
	if !r.bound {
		if r.require != nil {
			r.require(settings.Enabled || guard)
		}
	}
	status.Available = r.bound && err == nil
	active := settings.Enabled && status.Available
	r.store.SetPolicy(testlab.Policy{
		Enabled: active, Concurrency: settings.Concurrency, DefaultBudget: settings.DefaultBudget,
		MaxBudget: settings.MaxBudget, RequestsPerMinute: settings.RequestsPerMinute,
		IdleTimeout: time.Duration(settings.IdleTimeoutMinutes) * time.Minute,
		Retention:   time.Duration(settings.RetentionDays) * 24 * time.Hour,
	})
	status.Settings.Enabled = active
	switch {
	case active:
		status.State = "enabled"
	case settings.Enabled || guard || (r.bound && err != nil):
		status.State = "unavailable"
	}
	r.current.Store(&status)
}

func (r *labRuntime) prepare(ctx context.Context) error {
	dir, err := r.stateDir()
	if err != nil {
		return err
	}
	key, err := r.store.LoadAccountKey(ctx, dir)
	if err != nil {
		return err
	}
	if !r.recovered {
		if err := r.store.Recover(ctx); err != nil {
			return err
		}
		r.recovered = true
	}
	if r.bind != nil {
		if err := r.bind(key); err != nil {
			return err
		}
	}
	r.bound = true

	if r.started != nil {
		close(r.started)
	}
	return nil
}

func (r *labRuntime) runJanitor(ctx context.Context, logger *log.Logger) {
	select {
	case <-ctx.Done():
	case <-r.started:
		r.store.RunJanitor(ctx, func(error) {
			logger.Print("operation=test_lab stage=janitor reason=store_unavailable")
		})
	}
}
