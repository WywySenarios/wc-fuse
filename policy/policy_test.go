package policy

import (
	"os"
	"path/filepath"
	"testing"
)

const (
	exTarget      = "ex-target"
	exPreset      = "ex-preset"
	exOtherTarget = "ex-other-target"
	exOtherPreset = "ex-other-preset"

	exFSYAML      = "target_home: /ex/workspace\n"
	exTargetsYAML = "targets:\n  ex-target: ex-preset\n"
	exReadPreset  = "permissions:\n  - path: \"\"\n    read: true\n"
	exNextPreset  = "permissions:\n  - path: \"\"\n    read: true\n"
	exNextTargets = "targets:\n  ex-target: ex-other-preset\n"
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

// validDir returns a temp config with target ex-target -> preset ex-preset and a read-only preset.
func validDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, "fs.yaml", exFSYAML)
	write(t, dir, "targets.yaml", exTargetsYAML)
	write(t, dir, "presets/"+exPreset+".yaml", exReadPreset)
	return dir
}

func load(t *testing.T, presetYAML string) *Policy {
	t.Helper()
	dir := validDir(t)
	write(t, dir, "presets/"+exPreset+".yaml", presetYAML)
	cfg, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	_, p, ok := cfg.Resolve(exTarget)
	if !ok {
		t.Fatalf("Resolve(%s) failed", exTarget)
	}
	return p
}

func TestAllowedNoRuleDeniesAll(t *testing.T) {
	p := load(t, "permissions: []\n")
	for _, m := range []Mode{Read, Write, Execute} {
		if p.Allowed("ex-anything", m) {
			t.Errorf("%s must be denied when no rule matches (perms 000)", m)
		}
	}
}

func TestAllowedFirstMatchWins(t *testing.T) {
	p := load(t, `permissions:
  - path: ex-src
    write: false
  - path: ""
    write: true
`)
	if p.Allowed("ex-src/ex-file.go", Write) {
		t.Error("ex-src/ex-file.go should hit the first (ex-src) rule and be refused")
	}
	if !p.Allowed("ex-lib/ex-file.go", Write) {
		t.Error("ex-lib/ex-file.go should fall through to the catch-all and be allowed")
	}
}

func TestAllowedFirstMatchCatchAllShadowsLater(t *testing.T) {
	p := load(t, `permissions:
  - path: ""
    write: true
  - path: ex-src
    write: false
`)
	if !p.Allowed("ex-src/ex-file.go", Write) {
		t.Error("an early catch-all must shadow a later specific rule (first match wins)")
	}
}

func TestAllowedEntryMatch(t *testing.T) {
	p := load(t, `permissions:
  - path: ex-work
    write: true
    execute: true
`)
	if !p.Allowed("ex-work/ex-file", Write) {
		t.Error("ex-work/ex-file should be writable")
	}
	if !p.Allowed("ex-work/ex-file/", Write) {
		t.Error("a trailing slash should normalize")
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("Allowed on an absolute path must panic")
			}
		}()
		p.Allowed("/ex-work/ex-file", Write)
	}()
	if p.Allowed("ex-workshop/ex-file", Write) {
		t.Error("ex-workshop must not match the ex-work prefix")
	}
	if !p.Allowed("ex-work/ex-file", Execute) {
		t.Error("ex-work/ex-file execute should be allowed")
	}
}

func TestAllowedGlobMatch(t *testing.T) {
	p := load(t, `permissions:
  - path: "ex-test_*"
    write: false
  - path: "*.ex-test*"
    write: false
  - path: ""
    write: true
`)
	tests := []struct {
		name string
		rel  string
		want bool
	}{
		{name: "ex-test prefix", rel: "ex-test_hi.txt", want: false},
		{name: "ex-test segment", rel: "ex-dir/ex-test_x.py", want: false},
		{name: "ex-test subtree", rel: "ex-test_dir/ex-file.txt", want: false},
		{name: "dot ex-test", rel: "ex-file.ex-test.js", want: false},
		{name: "fallback", rel: "ex-hi.txt", want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := p.Allowed(tt.rel, Write); got != tt.want {
				t.Errorf("Allowed(%q, Write) = %v, want %v", tt.rel, got, tt.want)
			}
		})
	}
}

func TestAllowsProjectRoot(t *testing.T) {
	dir := validDir(t)
	write(t, dir, "project-roots.yaml", "project_roots:\n  - /ex/projects\n")
	cfg, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	cases := map[string]bool{
		"/ex/projects":       true,
		"/ex/projects/ex-wc": true,
		"/ex/projects-extra": false,
		"/ex":                false,
		"/ex-other":          false,
		"ex-relative/path":   false,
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
	if cfg.AllowsProjectRoot("/ex-anything") {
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
	write(t, dir, "presets/"+exOtherPreset+".yaml", "permissions:\n  - path: \"\"\n    read: true\n    write: false\n")
	write(t, dir, "targets.yaml", "targets:\n  ex-target: ex-preset\n  ex-other-target: ex-other-preset\n")
	cfg, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	preset, p, ok := cfg.Resolve(exTarget)
	if !ok || preset != exPreset || !p.Allowed("ex-path", Read) {
		t.Fatalf("Resolve(%s) = %q, %v, %v; want %q, readable, true", exTarget, preset, p != nil, ok, exPreset)
	}
	preset, p, ok = cfg.Resolve(exOtherTarget)
	if !ok || preset != exOtherPreset || p.Allowed("ex-path", Write) {
		t.Fatalf("Resolve(%s) = %q, %v, %v; want %q, not writable, true", exOtherTarget, preset, p != nil, ok, exOtherPreset)
	}
	if _, _, ok := cfg.Resolve("ex-missing"); ok {
		t.Error("Resolve(ex-missing) must fail")
	}
}

func TestLoadAllowsExplicitCatchAll(t *testing.T) {
	p := load(t, "permissions:\n  - path: \"\"\n    read: true\n")
	if !p.Allowed("ex-any/ex-path", Read) {
		t.Error("an explicit path: \"\" must match every path")
	}
}

func TestRegistryResolveAndReplace(t *testing.T) {
	cfg, err := Load(validDir(t))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	registry := NewRegistry(cfg)

	preset, store, ok := registry.Resolve(exTarget)
	if !ok || preset != exPreset {
		t.Fatalf("Resolve(%s) = %q, %v; want %q, true", exTarget, preset, ok, exPreset)
	}
	if !store.Current().Allowed("ex-path", Read) {
		t.Fatal("initial preset ex-preset should allow reads")
	}

	// A reload that removes ex-preset must make the existing store fail closed.
	nextDir := t.TempDir()
	write(t, nextDir, "fs.yaml", exFSYAML)
	write(t, nextDir, "targets.yaml", exNextTargets)
	write(t, nextDir, "presets/"+exOtherPreset+".yaml", exNextPreset)
	next, err := Load(nextDir)
	if err != nil {
		t.Fatalf("Load next: %v", err)
	}
	registry.Replace(next)

	if store.Current().Allowed("ex-path", Read) {
		t.Error("a removed preset's existing store must deny everything")
	}
	preset, store, ok = registry.Resolve(exTarget)
	if !ok || preset != exOtherPreset || !store.Current().Allowed("ex-path", Read) {
		t.Fatalf("Resolve(%s) after replace = %q, %v, %v; want %q, true, readable", exTarget, preset, ok, store != nil, exOtherPreset)
	}
}
