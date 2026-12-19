package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/WywySenarios/wc-fuse/policy"
	"github.com/WywySenarios/wc-fuse/protocol"
	wclog "github.com/WywySenarios/wc-log/log"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// Config configures the control-socket server.
type Config struct {
	// SocketPath is the unix socket the daemon listens on.
	SocketPath string
	// AllowedUID is the only peer uid accepted (the pod uid). Other
	// host-local users are rejected before any request is parsed.
	AllowedUID uint32
	// Policy is the reloadable host policy registry.
	Policy *policy.Registry
	// Mounts owns the per-project workspace mounts.
	Mounts *MountManager
	// Logger receives diagnostic messages. Optional.
	Logger *log.Logger
	// Log, when non-nil, records structured spans and logs for each request
	// and for mount lifecycle events. Optional.
	Log *wclog.Logger
}

// Server is the wc-fuse control-socket server.
type Server struct {
	cfg Config
	ln  *net.UnixListener

	mu     sync.Mutex
	closed bool
}

// NewServer binds the control socket. The socket is chmod 0666 because
// no group is shared across the host/pod uid boundary; authorization
// is by peer credentials, not file mode.
func NewServer(cfg Config) (*Server, error) {
	if cfg.SocketPath == "" {
		return nil, errors.New("daemon: socket path is required")
	}
	if cfg.Policy == nil {
		return nil, errors.New("daemon: policy registry is required")
	}
	if cfg.Mounts == nil {
		return nil, errors.New("daemon: mount manager is required")
	}
	if err := os.MkdirAll(filepath.Dir(cfg.SocketPath), 0o711); err != nil {
		return nil, err
	}
	if err := os.Remove(cfg.SocketPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: cfg.SocketPath, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(cfg.SocketPath, 0o666); err != nil {
		_ = ln.Close()
		return nil, err
	}
	return &Server{cfg: cfg, ln: ln}, nil
}

// Addr is the bound socket path.
func (s *Server) Addr() string { return s.ln.Addr().String() }

// Serve accepts connections until Close is called.
func (s *Server) Serve() error {
	for {
		conn, err := s.ln.AcceptUnix()
		if err != nil {
			if s.isClosed() {
				return nil
			}
			return err
		}
		go s.handle(conn)
	}
}

// Close stops the listener. It is idempotent.
func (s *Server) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()
	return s.ln.Close()
}

func (s *Server) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

func (s *Server) logf(format string, args ...any) {
	if s.cfg.Logger != nil {
		s.cfg.Logger.Printf(format, args...)
	}
}

// tracer returns the daemon tracer, or a no-op tracer when structured logging
// is disabled.
func (s *Server) tracer() trace.Tracer {
	if s.cfg.Log == nil {
		return noop.NewTracerProvider().Tracer("wc-fuse-daemon")
	}
	return s.cfg.Log.Tracer("wc-fuse-daemon")
}

func (s *Server) logInfo(ctx context.Context, msg string, attrs ...attribute.KeyValue) {
	if s.cfg.Log != nil {
		s.cfg.Log.InfoContext(ctx, msg, attrs...)
	}
}

func (s *Server) logWarn(ctx context.Context, msg string, attrs ...attribute.KeyValue) {
	if s.cfg.Log != nil {
		s.cfg.Log.WarnContext(ctx, msg, attrs...)
	}
}

func (s *Server) logError(ctx context.Context, msg string, attrs ...attribute.KeyValue) {
	if s.cfg.Log != nil {
		s.cfg.Log.ErrorContext(ctx, msg, attrs...)
	}
}

func (s *Server) handle(conn *net.UnixConn) {
	defer conn.Close()

	uid, err := peerUID(conn)
	if err != nil {
		s.logf("peer credentials unavailable: %v", err)
		return
	}
	if uid != s.cfg.AllowedUID {
		s.logWarn(context.Background(), "fuse.denied",
			attribute.String("reason", "uid"),
			attribute.Int("uid", int(uid)),
			attribute.Int("allowed_uid", int(s.cfg.AllowedUID)),
		)
		s.logf("rejected connection from uid %d (allowed %d)", uid, s.cfg.AllowedUID)
		return
	}

	dec := json.NewDecoder(conn)
	enc := json.NewEncoder(conn)
	for {
		var req protocol.Request
		if err := dec.Decode(&req); err != nil {
			return
		}
		if err := enc.Encode(s.dispatch(&req)); err != nil {
			return
		}
	}
}

// dispatch wraps one request in a span and attaches the span to the log lines
// emitted while handling it.
func (s *Server) dispatch(req *protocol.Request) protocol.Response {
	started := time.Now()
	attrs := []attribute.KeyValue{
		attribute.String("op", req.Op),
		attribute.String("session_id", req.SessionID),
	}
	if req.ProjectRoot != "" {
		attrs = append(attrs, attribute.String("project_root", req.ProjectRoot))
	}
	if req.Target != "" {
		attrs = append(attrs, attribute.String("target", req.Target))
	}
	ctx, span := s.tracer().Start(context.Background(), "fuse.request", trace.WithAttributes(attrs...))
	defer span.End()

	resp := s.dispatchOp(ctx, req, started)
	span.SetAttributes(
		attribute.Bool("ok", resp.OK),
		attribute.Int("open_mounts", resp.OpenMounts),
	)
	if !resp.OK {
		span.SetStatus(codes.Error, resp.Error)
	}
	return resp
}

func (s *Server) dispatchOp(ctx context.Context, req *protocol.Request, started time.Time) protocol.Response {
	elapsed := func() int64 { return time.Since(started).Milliseconds() }

	switch req.Op {
	case protocol.OpMount:
		if req.ProjectRoot == "" {
			return errResp(protocol.CodeBadRequest, "project_root is required")
		}
		if req.SessionID == "" {
			return errResp(protocol.CodeBadRequest, "session_id is required")
		}
		if req.Target == "" {
			return errResp(protocol.CodeBadRequest, "target is required")
		}
		if !s.cfg.Policy.AllowsProjectRoot(req.ProjectRoot) {
			s.logWarn(ctx, "fuse.denied",
				attribute.String("reason", "project-root"),
				attribute.String("session_id", req.SessionID),
				attribute.String("project_root", req.ProjectRoot),
			)
			return errResp(protocol.CodeDenied, "project_root is outside the configured project-roots")
		}
		preset, store, ok := s.cfg.Policy.Resolve(req.Target)
		if !ok {
			s.logWarn(ctx, "fuse.denied",
				attribute.String("reason", "target"),
				attribute.String("session_id", req.SessionID),
				attribute.String("project_root", req.ProjectRoot),
				attribute.String("target", req.Target),
			)
			return errResp(protocol.CodeDenied, "target is not mapped to a configured preset")
		}
		mp, err := s.cfg.Mounts.Mount(req.SessionID, req.ProjectRoot, preset, store)
		if err != nil {
			s.logError(ctx, "fuse.error",
				attribute.String("op", req.Op),
				attribute.String("session_id", req.SessionID),
				attribute.String("project_root", req.ProjectRoot),
				attribute.String("preset", preset),
				attribute.String("error", err.Error()),
			)
			return errResp(protocol.CodeInternal, err.Error())
		}
		open := s.cfg.Mounts.OpenMounts()
		hash := MountHash(req.ProjectRoot, preset)
		trace.SpanFromContext(ctx).SetAttributes(
			attribute.String("preset", preset),
			attribute.String("mount_hash", hash),
		)
		s.logInfo(ctx, "fuse.mount",
			attribute.String("session_id", req.SessionID),
			attribute.String("project_root", req.ProjectRoot),
			attribute.String("preset", preset),
			attribute.String("mount_hash", hash),
			attribute.String("mount_point", mp),
			attribute.Int("open_mounts", open),
			attribute.Int64("duration_ms", elapsed()),
		)
		return protocol.Response{OK: true, MountPoint: mp, OpenMounts: open}

	case protocol.OpUnmount:
		if req.ProjectRoot == "" {
			return errResp(protocol.CodeBadRequest, "project_root is required")
		}
		if err := s.cfg.Mounts.Unmount(req.SessionID, req.ProjectRoot); err != nil {
			s.logError(ctx, "fuse.error",
				attribute.String("op", req.Op),
				attribute.String("session_id", req.SessionID),
				attribute.String("project_root", req.ProjectRoot),
				attribute.String("error", err.Error()),
			)
			return errResp(protocol.CodeInternal, err.Error())
		}
		open := s.cfg.Mounts.OpenMounts()
		s.logInfo(ctx, "fuse.unmount",
			attribute.String("session_id", req.SessionID),
			attribute.String("project_root", req.ProjectRoot),
			attribute.Bool("forced", req.SessionID == ""),
			attribute.Int("open_mounts", open),
			attribute.Int64("duration_ms", elapsed()),
		)
		return protocol.Response{OK: true, OpenMounts: open}

	case protocol.OpStatus:
		return protocol.Response{OK: true, OpenMounts: s.cfg.Mounts.OpenMounts()}

	default:
		return errResp(protocol.CodeBadRequest, "unknown op")
	}
}

func errResp(code, msg string) protocol.Response {
	return protocol.Response{OK: false, Code: code, Error: msg}
}
