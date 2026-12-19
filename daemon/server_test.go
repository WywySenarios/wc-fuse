package daemon

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WywySenarios/wc-fuse/policy"
	"github.com/WywySenarios/wc-fuse/protocol"
)

const (
	exTarget        = "ex-target"
	exOtherTarget   = "ex-other-target"
	exUnknownTarget = "ex-unknown-target"
)

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func policyRegistry(t *testing.T, roots ...string) *policy.Registry {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "fs.yaml"), "target_home: /home/wc/workspace\n")
	writeFile(t, filepath.Join(dir, "targets.yaml"), "targets:\n  ex-target: ex-base\n  ex-other-target: ex-ro\n")
	if err := os.MkdirAll(filepath.Join(dir, "presets"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "presets", "ex-base.yaml"),
		"permissions:\n  - path: \"\"\n    read: true\n    write: true\n    execute: true\n")
	writeFile(t, filepath.Join(dir, "presets", "ex-ro.yaml"),
		"permissions:\n  - path: \"\"\n    read: true\n    execute: true\n")
	var b strings.Builder
	b.WriteString("project_roots:\n")
	for _, r := range roots {
		fmt.Fprintf(&b, "  - %s\n", r)
	}
	writeFile(t, filepath.Join(dir, "project-roots.yaml"), b.String())
	cfg, err := policy.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return policy.NewRegistry(cfg)
}

func newTestServer(t *testing.T, allowedUID uint32, roots ...string) (*fakeMounter, string) {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "ctl", "wc-fuse.sock")
	fake := newFakeMounter()
	mounts := NewMountManager(fake, filepath.Join(t.TempDir(), "workspace"))
	srv, err := NewServer(Config{
		SocketPath: socket,
		AllowedUID: allowedUID,
		Policy:     policyRegistry(t, roots...),
		Mounts:     mounts,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	go func() { _ = srv.Serve() }()
	t.Cleanup(func() { _ = srv.Close() })
	return fake, socket
}

func roundTrip(t *testing.T, socket string, req protocol.Request) protocol.Response {
	t.Helper()
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		t.Fatalf("encode: %v", err)
	}
	var resp protocol.Response
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return resp
}

func TestServerMountUnmountStatus(t *testing.T) {
	_, socket := newTestServer(t, uint32(os.Getuid()), "/srv/wc/projects")
	root := "/srv/wc/projects/proj"

	resp := roundTrip(t, socket, protocol.Request{Op: protocol.OpMount, SessionID: "s1", ProjectRoot: root, Target: exTarget})
	if !resp.OK {
		t.Fatalf("mount failed: %s %s", resp.Code, resp.Error)
	}
	if resp.MountPoint == "" {
		t.Error("mount response must carry a mount point")
	}
	if resp.OpenMounts != 1 {
		t.Errorf("open mounts = %d, want 1", resp.OpenMounts)
	}

	if got := roundTrip(t, socket, protocol.Request{Op: protocol.OpStatus}); got.OpenMounts != 1 {
		t.Errorf("status open mounts = %d, want 1", got.OpenMounts)
	}

	resp = roundTrip(t, socket, protocol.Request{Op: protocol.OpUnmount, ProjectRoot: root})
	if !resp.OK || resp.OpenMounts != 0 {
		t.Errorf("unmount = %+v, want ok with 0 open mounts", resp)
	}
}

func TestServerSessionRefcount(t *testing.T) {
	const root = "/srv/wc/projects/proj"

	t.Run("shared holders", func(t *testing.T) {
		fake, socket := newTestServer(t, uint32(os.Getuid()), "/srv/wc/projects")

		resp := roundTrip(t, socket, protocol.Request{Op: protocol.OpMount, SessionID: "s1", ProjectRoot: root, Target: exTarget})
		if !resp.OK {
			t.Fatalf("mount s1 failed: %s %s", resp.Code, resp.Error)
		}
		if resp.OpenMounts != 1 {
			t.Errorf("open mounts after s1 mount = %d, want 1", resp.OpenMounts)
		}
		if got := fake.count(); got != 1 {
			t.Errorf("backing mounts after s1 mount = %d, want 1", got)
		}

		resp = roundTrip(t, socket, protocol.Request{Op: protocol.OpMount, SessionID: "s2", ProjectRoot: root, Target: exTarget})
		if !resp.OK {
			t.Fatalf("mount s2 failed: %s %s", resp.Code, resp.Error)
		}
		if resp.OpenMounts != 1 {
			t.Errorf("open mounts after s2 mount = %d, want 1", resp.OpenMounts)
		}
		if got := fake.count(); got != 1 {
			t.Errorf("backing mounts after s2 mount = %d, want 1", got)
		}

		resp = roundTrip(t, socket, protocol.Request{Op: protocol.OpUnmount, SessionID: "s1", ProjectRoot: root})
		if !resp.OK {
			t.Fatalf("unmount s1 failed: %s %s", resp.Code, resp.Error)
		}
		if resp.OpenMounts != 1 {
			t.Errorf("open mounts after s1 unmount = %d, want 1", resp.OpenMounts)
		}
		if got := fake.count(); got != 1 {
			t.Errorf("backing mounts after s1 unmount = %d, want 1 (shared mount must stay)", got)
		}

		if got := roundTrip(t, socket, protocol.Request{Op: protocol.OpStatus}); got.OpenMounts != 1 {
			t.Errorf("status open mounts after s1 unmount = %d, want 1", got.OpenMounts)
		}

		resp = roundTrip(t, socket, protocol.Request{Op: protocol.OpUnmount, SessionID: "s2", ProjectRoot: root})
		if !resp.OK {
			t.Fatalf("unmount s2 failed: %s %s", resp.Code, resp.Error)
		}
		if resp.OpenMounts != 0 {
			t.Errorf("open mounts after s2 unmount = %d, want 0", resp.OpenMounts)
		}
		if got := fake.count(); got != 0 {
			t.Errorf("backing mounts after s2 unmount = %d, want 0", got)
		}
	})

	t.Run("force teardown", func(t *testing.T) {
		fake, socket := newTestServer(t, uint32(os.Getuid()), "/srv/wc/projects")

		for _, session := range []string{"s1", "s2"} {
			resp := roundTrip(t, socket, protocol.Request{Op: protocol.OpMount, SessionID: session, ProjectRoot: root, Target: exTarget})
			if !resp.OK {
				t.Fatalf("mount %s failed: %s %s", session, resp.Code, resp.Error)
			}
		}
		if got := fake.count(); got != 1 {
			t.Errorf("backing mounts after two sessions mount = %d, want 1", got)
		}

		resp := roundTrip(t, socket, protocol.Request{Op: protocol.OpUnmount, ProjectRoot: root})
		if !resp.OK {
			t.Fatalf("force unmount failed: %s %s", resp.Code, resp.Error)
		}
		if resp.OpenMounts != 0 {
			t.Errorf("open mounts after force unmount = %d, want 0", resp.OpenMounts)
		}
		if got := fake.count(); got != 0 {
			t.Errorf("backing mounts after force unmount = %d, want 0", got)
		}
	})
}

func TestServerSeparatesPresetsForOneRoot(t *testing.T) {
	const root = "/srv/wc/projects/proj"
	fake, socket := newTestServer(t, uint32(os.Getuid()), "/srv/wc/projects")

	first := roundTrip(t, socket, protocol.Request{Op: protocol.OpMount, SessionID: "s1", ProjectRoot: root, Target: exTarget})
	if !first.OK {
		t.Fatalf("mount target t failed: %s %s", first.Code, first.Error)
	}
	second := roundTrip(t, socket, protocol.Request{Op: protocol.OpMount, SessionID: "s2", ProjectRoot: root, Target: exOtherTarget})
	if !second.OK {
		t.Fatalf("mount target ro failed: %s %s", second.Code, second.Error)
	}
	if first.MountPoint == second.MountPoint {
		t.Errorf("different presets on one root returned the same mount point %q", first.MountPoint)
	}
	if first.OpenMounts != 1 || second.OpenMounts != 2 {
		t.Errorf("open mounts = %d, %d; want 1, 2", first.OpenMounts, second.OpenMounts)
	}
	if got := fake.count(); got != 2 {
		t.Errorf("backing mounts = %d, want 2", got)
	}

	resp := roundTrip(t, socket, protocol.Request{Op: protocol.OpUnmount, SessionID: "s1", ProjectRoot: root})
	if !resp.OK {
		t.Fatalf("unmount s1 failed: %s %s", resp.Code, resp.Error)
	}
	if resp.OpenMounts != 1 || fake.count() != 1 {
		t.Errorf("after s1 unmount: open = %d, backing = %d; want 1, 1", resp.OpenMounts, fake.count())
	}

	resp = roundTrip(t, socket, protocol.Request{Op: protocol.OpUnmount, SessionID: "s2", ProjectRoot: root})
	if !resp.OK {
		t.Fatalf("unmount s2 failed: %s %s", resp.Code, resp.Error)
	}
	if resp.OpenMounts != 0 || fake.count() != 0 {
		t.Errorf("after s2 unmount: open = %d, backing = %d; want 0, 0", resp.OpenMounts, fake.count())
	}
}

func TestServerDeniesOutsideAllowlist(t *testing.T) {
	_, socket := newTestServer(t, uint32(os.Getuid()), "/srv/wc/projects")

	resp := roundTrip(t, socket, protocol.Request{Op: protocol.OpMount, SessionID: "s1", ProjectRoot: "/etc", Target: exTarget})
	if resp.OK {
		t.Fatal("mount of a root outside the allowlist must be refused")
	}
	if resp.Code != protocol.CodeDenied {
		t.Errorf("code = %q, want %q", resp.Code, protocol.CodeDenied)
	}
}

func TestServerDeniesUnmappedTarget(t *testing.T) {
	_, socket := newTestServer(t, uint32(os.Getuid()), "/srv/wc/projects")

	resp := roundTrip(t, socket, protocol.Request{Op: protocol.OpMount, SessionID: "s1", ProjectRoot: "/srv/wc/projects/proj", Target: exUnknownTarget})
	if resp.OK {
		t.Fatal("mount with an unmapped target must be refused")
	}
	if resp.Code != protocol.CodeDenied {
		t.Errorf("code = %q, want %q", resp.Code, protocol.CodeDenied)
	}
}

func TestServerBadRequests(t *testing.T) {
	_, socket := newTestServer(t, uint32(os.Getuid()), "/srv/wc/projects")

	if resp := roundTrip(t, socket, protocol.Request{Op: "bogus"}); resp.Code != protocol.CodeBadRequest {
		t.Errorf("unknown op code = %q, want %q", resp.Code, protocol.CodeBadRequest)
	}
	if resp := roundTrip(t, socket, protocol.Request{Op: protocol.OpMount}); resp.Code != protocol.CodeBadRequest {
		t.Errorf("missing project_root code = %q, want %q", resp.Code, protocol.CodeBadRequest)
	}
	if resp := roundTrip(t, socket, protocol.Request{Op: protocol.OpMount, ProjectRoot: "/srv/wc/projects/proj"}); resp.Code != protocol.CodeBadRequest {
		t.Errorf("missing session_id code = %q, want %q", resp.Code, protocol.CodeBadRequest)
	}
	if resp := roundTrip(t, socket, protocol.Request{Op: protocol.OpMount, SessionID: "s1", ProjectRoot: "/srv/wc/projects/proj"}); resp.Code != protocol.CodeBadRequest {
		t.Errorf("missing target code = %q, want %q", resp.Code, protocol.CodeBadRequest)
	}
}

func TestServerRejectsForeignUID(t *testing.T) {
	// The test process uid is not the allowed uid; its connection must be
	// closed before any request is served.
	_, socket := newTestServer(t, uint32(os.Getuid())+1, "/srv/wc/projects")

	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	encErr := json.NewEncoder(conn).Encode(protocol.Request{Op: protocol.OpStatus})
	var resp protocol.Response
	decErr := json.NewDecoder(conn).Decode(&resp)
	if encErr == nil && decErr == nil {
		t.Fatal("a foreign-uid connection must not receive a response")
	}
}
