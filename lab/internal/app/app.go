// Package app wires the lab's serve command together: the login password,
// the run store, the Docker deployer, the scheduler with its recovery after
// a previous lab process, and the web UI. The serve subcommand and the
// end-to-end test (lab/test) build the lab through it, so the test drives
// the same wiring a user starts.
package app

import (
	"context"
	"log"
	"net/http"
	"time"

	"github.com/rabbicse/distcache/lab/internal/auth"
	"github.com/rabbicse/distcache/lab/internal/config"
	"github.com/rabbicse/distcache/lab/internal/deploy"
	"github.com/rabbicse/distcache/lab/internal/docker"
	"github.com/rabbicse/distcache/lab/internal/run"
	"github.com/rabbicse/distcache/lab/internal/web"
)

// Timeouts of New.
const (
	// DockerProbeTimeout bounds the first call to the Docker socket.
	DockerProbeTimeout = 5 * time.Second
	// RecoverTimeout bounds removing what a previous lab process left.
	RecoverTimeout = 2 * time.Minute
)

// App is a wired lab, ready to serve.
type App struct {
	// Config is the configuration, with the password resolved.
	Config config.Config
	// Scheduler starts and follows runs.
	Scheduler *run.Scheduler
	// Store holds the run records.
	Store *run.Store
	// DockerErr is why Docker is unavailable; nil when it is available.
	DockerErr error
	// Web is what Handler builds the UI from. A caller may change it
	// (the end-to-end test sets AllowCustomKV) before calling Handler.
	Web web.Deps
}

// New wires a lab from cfg. It makes sure a UI reachable from other hosts
// has a password (logging only the path of a generated one, never the
// password), opens the store, connects to Docker and removes what a
// previous lab process left behind. Without a usable Docker socket it still
// returns a lab, whose pages say Docker is unavailable and whose runs are
// disabled. Only a password or store failure is an error.
func New(cfg config.Config, build run.BuildInfo, logger *log.Logger) (*App, error) {
	generated, err := auth.EnsurePassword(&cfg)
	if err != nil {
		return nil, err
	}
	if generated != "" {
		logger.Printf("the login password is in %s", generated)
	}

	store, err := run.OpenStore(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	store.SetLogger(logger)

	// A nil interface, not a nil *deploy.Docker, when Docker is
	// unavailable: the scheduler and the UI test for nil.
	var (
		deployer deploy.Deployer
		preparer deploy.Preparer
	)
	client := docker.New(cfg.DockerSocket)
	vctx, cancel := context.WithTimeout(context.Background(), DockerProbeTimeout)
	_, dockerErr := client.Negotiate(vctx)
	cancel()
	if dockerErr != nil {
		logger.Printf("Docker unavailable at %s: %v; serving without runs", cfg.DockerSocket, dockerErr)
	} else {
		d := deploy.NewDocker(client, cfg)
		deployer, preparer = d, d
	}

	sched := run.NewScheduler(deployer, preparer, store, cfg, build, nil)
	rctx, cancel := context.WithTimeout(context.Background(), RecoverTimeout)
	if err := sched.Recover(rctx); err != nil {
		logger.Printf("recovering after the last run: %v", err)
	}
	cancel()

	guard := &auth.Guard{Password: cfg.Password, Sessions: auth.NewSessions(nil), Loopback: cfg.Loopback()}
	return &App{
		Config:    cfg,
		Scheduler: sched,
		Store:     store,
		DockerErr: dockerErr,
		Web: web.Deps{
			Guard:     guard,
			Scheduler: sched,
			Store:     store,
			Deployer:  deployer,
			DockerErr: dockerErr,
			Config:    cfg,
			Version:   build.Version,
		},
	}, nil
}

// Handler returns the web UI built from a.Web.
func (a *App) Handler() http.Handler { return web.New(a.Web) }
