package policy

import (
	"os"
	"path/filepath"
	"testing"
)

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	full := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// validDir returns a temp config with target t -> preset p and a read-only p.
func validDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, "fs.yaml", "target_home: /home/wc/workspace\n")
	write(t, dir, "targets.yaml", "targets:\n  t: p\n")
	write(t, dir, "presets/p.yaml", "permissions:\n  - path: \"\"\n    read: true\n")
	return dir
}

func load(t *testing.T, presetYAML string) *Policy {
	t.Helper()
	dir := validDir(t)
	write(t, dir, "presets/p.yaml", presetYAML)
	cfg, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	_, p, ok := cfg.Resolve("t")
	if !ok {
		t.Fatal("Resolve(t) failed")
	}
	return p
}

func TestAllowedNoRuleDeniesAll(t *testing.T) {
	p := load(t, "permissions: []\n")
	for _, m := range []Mode{Read, Write, Execute} {
		if p.Allowed("anything/at/all", m) {
			t.Errorf("%s must be denied when no rule matches (perms 000)", m)
		}
	}
}

func TestAllowedFirstMatchWins(t *testing.T) {
	p := load(t, `permissions:
  - path: src
    write: false
  - path: ""
    write: true
`)
	if p.Allowed("src/a.go", Write) {
		t.Error("src/a.go should hit the first (src) rule and be refused")
	}
	if !p.Allowed("lib/a.go", Write) {
		t.Error("lib/a.go should fall through to the catch-all and be allowed")
	}
}

func TestAllowedFirstMatchCatchAllShadowsLater(t *testing.T) {
	p := load(t, `permissions:
  - path: ""
    write: true
  - path: src
    write: false
`)
	if !p.Allowed("src/a.go", Write) {
		t.Error("an early catch-all must shadow a later specific rule (first match wins)")
	}
}

func TestAllowedEntryMatch(t *testing.T) {
	p := load(t, `permissions:
  - path: work
    write: true
    execute: true
`)
	if !p.Allowed("work/x", Write) {
		t.Error("work/x should be writable")
	}
	if !p.Allowed("work/x/", Write) {
		t.Error("a trailing slash should normalize")
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("Allowed on an absolute path must panic")
			}
		}()
		p.Allowed("/work/x", Write)
	}()
	if p.Allowed("workshop/x", Write) {
		t.Error("workshop must not match the work prefix")
	}
	if !p.Allowed("work/x", Execute) {
		t.Error("work/x execute should be allowed")
	}
}

func TestAllowsProjectRoot(t *testing.T) {
	dir := validDir(t)
	write(t, dir, "project-roots.yaml", "project_roots:\n  - /srv/wc/projects\n")
	cfg, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	cases := map[string]bool{
		"/srv/wc/projects":    true,
		"/srv/wc/projects/wc": true,
		"/srv/wc/projectsfoo": false,
		"/srv/wc":             false,
		"/etc":                false,
		"relative/path":       false,
	}
	for path, want := range cases {
		if got := cfg.AllowsProjectRoot(path); got != want {
			t.Errorf("AllowsProjectRoot(%q) = %v, want %v", path, got, want)
		}
	}
}

func TestLoadMissingProjectRootsDeniesAll(t *testing.T) {
	cfg, err := Load(validDir(t))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.AllowsProjectRoot("/anything") {
		t.Error("a missing project-roots file must deny every root (fail closed)")
	}
}

func TestLoadRequiresFSYAML(t *testing.T) {
	dir := validDir(t)
	if err := os.Remove(filepath.Join(dir, "fs.yaml")); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil {
		t.Error("Load without fs.yaml should fail")
	}
}

func TestLoadRequiresTargetsYAML(t *testing.T) {
	dir := validDir(t)
	if err := os.Remove(filepath.Join(dir, "targets.yaml")); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil {
		t.Error("Load without targets.yaml should fail")
	}
}

func TestLoadRequiresPresetsDir(t *testing.T) {
	dir := validDir(t)
	if err := os.RemoveAll(filepath.Join(dir, "presets")); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil {
		t.Error("Load without a presets directory should fail")
	}
}

func TestResolveTargetToPreset(t *testing.T) {
	dir := validDir(t)
	write(t, dir, "presets/ro.yaml", "permissions:\n  - path: \"\"\n    read: true\n    write: false\n")
	write(t, dir, "targets.yaml", "targets:\n  t: p\n  u: ro\n")
	cfg, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	preset, p, ok := cfg.Resolve("t")
	if !ok || preset != "p" || !p.Allowed("x", Read) {
		t.Fatalf("Resolve(t) = %q, %v, %v; want p, readable, true", preset, p != nil, ok)
	}
	preset, p, ok = cfg.Resolve("u")
	if !ok || preset != "ro" || p.Allowed("x", Write) {
		t.Fatalf("Resolve(u) = %q, %v, %v; want ro, not writable, true", preset, p != nil, ok)
	}
	if _, _, ok := cfg.Resolve("missing"); ok {
		t.Error("Resolve(missing) must fail")
	}
}

func TestLoadAllowsExplicitCatchAll(t *testing.T) {
	p := load(t, "permissions:\n  - path: \"\"\n    read: true\n")
	if !p.Allowed("any/path/at/all", Read) {
		t.Error("an explicit path: \"\" must match every path")
	}
}

func TestRegistryResolveAndReplace(t *testing.T) {
	cfg, err := Load(validDir(t))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	registry := NewRegistry(cfg)

	preset, store, ok := registry.Resolve("t")
	if !ok || preset != "p" {
		t.Fatalf("Resolve(t) = %q, %v; want p, true", preset, ok)
	}
	if !store.Current().Allowed("x", Read) {
		t.Fatal("initial preset p should allow reads")
	}

	// A reload that removes preset p must make the existing store fail closed.
	nextDir := t.TempDir()
	write(t, nextDir, "fs.yaml", "target_home: /home/wc/workspace\n")
	write(t, nextDir, "targets.yaml", "targets:\n  t: q\n")
	write(t, nextDir, "presets/q.yaml", "permissions:\n  - path: \"\"\n    read: true\n")
	next, err := Load(nextDir)
	if err != nil {
		t.Fatalf("Load next: %v", err)
	}
	registry.Replace(next)

	if store.Current().Allowed("x", Read) {
		t.Error("a removed preset's existing store must deny everything")
	}
	preset, store, ok = registry.Resolve("t")
	if !ok || preset != "q" || !store.Current().Allowed("x", Read) {
		t.Fatalf("Resolve(t) after replace = %q, %v, %v; want q, true, readable", preset, ok, store != nil)
	}
}
