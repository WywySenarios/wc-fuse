// Command wc-fuse-daemon is the host-side wc-fuse daemon.
//
// It reads the host policy (fs.yaml + project-roots.yaml) from the
// config clone under /etc/wc/config.d, listens on the control socket,
// and serves per-project workspace mounts for the pod.
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/WywySenarios/wc-fuse/daemon"
	"github.com/WywySenarios/wc-fuse/fusefs"
	"github.com/WywySenarios/wc-fuse/policy"
	wclog "github.com/WywySenarios/wc-log/log"
	"go.opentelemetry.io/otel/attribute"
)

func main() {
	var (
		socket       = flag.String("socket", "/dev/wc/control/wc-fuse.sock", "control socket path")
		workspace    = flag.String("workspace", "/dev/wc/workspace", "workspace mount tree")
		configDir    = flag.String("config", "/etc/wc/config.d", "host config clone")
		allowedUID   = flag.Uint("allowed-uid", 10001, "pod uid allowed to connect")
		reloadEvery  = flag.Duration("reload-interval", 2*time.Second, "policy reload poll interval (0 disables)")
		otelEndpoint = flag.String("otel-endpoint", "", "OTLP/HTTP endpoint for structured logs and spans (empty disables)")
		logDir       = flag.String("log-dir", "", "JSONL fallback directory (default: <tmp>/wc-logs)")
	)
	flag.Parse()

	pol, err := policy.Load(*configDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "wc-fuse-daemon:", err)
		os.Exit(1)
	}
	store := policy.NewStore(pol)

	// Telemetry is optional and must never keep the daemon down. A bad
	// endpoint disables it; the daemon still serves mounts.
	var logger *wclog.Logger
	if *otelEndpoint != "" {
		dir := *logDir
		if dir == "" {
			dir = filepath.Join(os.TempDir(), "wc-logs")
		}
		logger, err = wclog.New(wclog.LoggerConfig{
			ServiceName: "wc-fuse-daemon",
			Endpoint:    *otelEndpoint,
			LogDir:      dir,
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, "wc-fuse-daemon: telemetry disabled:", err)
			logger = nil
		} else {
			defer func() { _ = logger.Shutdown() }()
		}
	}

	mounts := daemon.NewMountManager(fuseMounter{log: logger}, *workspace)
	srv, err := daemon.NewServer(daemon.Config{
		SocketPath: *socket,
		AllowedUID: uint32(*allowedUID),
		Policy:     store,
		Mounts:     mounts,
		Logger:     log.New(os.Stderr, "wc-fuse-daemon: ", log.LstdFlags),
		Log:        logger,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "wc-fuse-daemon:", err)
		os.Exit(1)
	}

	if *reloadEvery > 0 {
		stop := make(chan struct{})
		defer close(stop)
		go watchPolicy(*configDir, store, *reloadEvery, stop, logger)
	}

	go handleSignals(srv, logger)

	log.Printf("listening on %s (workspace %s, allowed uid %d, %d project root(s))",
		srv.Addr(), *workspace, *allowedUID, len(pol.ProjectRoots()))
	if logger != nil {
		logger.Info("fuse.start",
			attribute.String("socket", srv.Addr()),
			attribute.String("workspace", *workspace),
			attribute.Int("allowed_uid", int(*allowedUID)),
			attribute.Int("project_roots", len(pol.ProjectRoots())),
		)
	}
	if err := srv.Serve(); err != nil {
		fmt.Fprintln(os.Stderr, "wc-fuse-daemon:", err)
		os.Exit(1)
	}
}

// fuseMounter adapts fusefs.Mount to daemon.Mounter.
type fuseMounter struct {
	log *wclog.Logger
}

func (f fuseMounter) Mount(target, mountpoint string, store *policy.Store) (daemon.MountServer, error) {
	srv, err := fusefs.Mount(target, mountpoint, store,
		fusefs.WithLogger(f.log),
		fusefs.WithProjectHash(daemon.ProjectHash(target)),
	)
	if err != nil {
		return nil, err
	}
	return srv, nil
}

// watchPolicy reloads the policy when fs.yaml or project-roots.yaml
// changes, so a host-side config change takes effect without a restart
// and without touching the pod.
func watchPolicy(dir string, store *policy.Store, every time.Duration, stop <-chan struct{}, logger *wclog.Logger) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()

	last := latestModTime(dir)
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			mt := latestModTime(dir)
			if !mt.After(last) {
				continue
			}
			started := time.Now()
			pol, err := policy.Load(dir)
			if err != nil {
				log.Printf("policy reload failed: %v", err)
				if logger != nil {
					logger.Error("fuse.policy.reload",
						attribute.String("config_dir", dir),
						attribute.Bool("ok", false),
						attribute.String("error", err.Error()),
						attribute.Int64("duration_ms", time.Since(started).Milliseconds()),
					)
				}
				continue
			}
			store.Replace(pol)
			last = mt
			log.Printf("policy reloaded from %s", dir)
			if logger != nil {
				logger.Info("fuse.policy.reload",
					attribute.String("config_dir", dir),
					attribute.Bool("ok", true),
					attribute.Int("project_roots", len(pol.ProjectRoots())),
					attribute.Int64("duration_ms", time.Since(started).Milliseconds()),
				)
			}
		}
	}
}

func latestModTime(dir string) time.Time {
	var latest time.Time
	for _, name := range []string{"fs.yaml", "project-roots.yaml"} {
		info, err := os.Stat(dir + "/" + name)
		if err != nil {
			continue
		}
		if info.ModTime().After(latest) {
			latest = info.ModTime()
		}
	}
	return latest
}

func handleSignals(srv *daemon.Server, logger *wclog.Logger) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)
	<-ch
	log.Printf("shutting down")
	if logger != nil {
		logger.Info("fuse.stop")
	}
	_ = srv.Close()
}
