// Package policy is WywyCode's host-side filesystem policy engine.
package policy

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Mode is a requested filesystem operation.
type Mode int

const (
	// Read is a read access.
	Read Mode = iota
	// Write is a write access.
	Write
	// Execute is a directory traversal / execute access.
	Execute
)

func (m Mode) String() string {
	switch m {
	case Read:
		return "read"
	case Write:
		return "write"
	case Execute:
		return "execute"
	default:
		panic(fmt.Sprintf("policy: invalid Mode %d", int(m)))
	}
}

// Default permission bits.
const (
	defaultRead    = false
	defaultWrite   = false
	defaultExecute = false
)

// Entry is one per-path rwx rule.
type Entry struct {
	Path    string `yaml:"path"`
	Read    *bool  `yaml:"read"`
	Write   *bool  `yaml:"write"`
	Execute *bool  `yaml:"execute"`
}

func (e Entry) allows(m Mode) bool {
	switch m {
	case Read:
		if e.Read != nil {
			return *e.Read
		}
		return defaultRead
	case Write:
		if e.Write != nil {
			return *e.Write
		}
		return defaultWrite
	case Execute:
		if e.Execute != nil {
			return *e.Execute
		}
		return defaultExecute
	default:
		return false
	}
}

// Policy is one loaded permission preset.
type Policy struct {
	entries []Entry
}

// Config is the host-side policy configuration shared by all mounts.
type Config struct {
	targetHome   string
	projectRoots []string
	targets      map[string]string
	presets      map[string]*Policy
}

// TargetHome is the in-pod workspace root the mount is exposed at.
func (c *Config) TargetHome() string { return c.targetHome }

// ProjectRoots returns the allowed project roots, in file order.
func (c *Config) ProjectRoots() []string {
	out := make([]string, len(c.projectRoots))
	copy(out, c.projectRoots)
	return out
}

// Load reads fs.yaml, targets.yaml, presets/*.yaml, and project-roots.yaml from dir without schema validation.
func Load(dir string) (*Config, error) {
	fsPath := filepath.Join(dir, "fs.yaml")
	var fsCfg fsFile
	if err := decode(fsPath, &fsCfg); err != nil {
		return nil, fmt.Errorf("policy: read %s: %w", fsPath, err)
	}

	targetsPath := filepath.Join(dir, "targets.yaml")
	var targetsCfg targetsFile
	if err := decode(targetsPath, &targetsCfg); err != nil {
		return nil, fmt.Errorf("policy: read %s: %w", targetsPath, err)
	}

	presets, err := loadPresets(dir)
	if err != nil {
		return nil, err
	}

	cfg := &Config{
		targetHome: fsCfg.TargetHome,
		targets:    targetsCfg.Targets,
		presets:    presets,
	}

	prPath := filepath.Join(dir, "project-roots.yaml")
	var prCfg projectRootsFile
	if err := decode(prPath, &prCfg); err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return nil, fmt.Errorf("policy: read %s: %w", prPath, err)
	}
	cfg.projectRoots = prCfg.ProjectRoots
	return cfg, nil
}

// Allowed reports whether an operation relative to the workspace root is permitted.
func (p *Policy) Allowed(rel string, m Mode) bool {
	rel = normalizeWorkspaceRelativePath(rel)
	for _, e := range p.entries {
		if matchEntryPath(e.Path, rel) {
			return e.allows(m) // first match wins
		}
	}
	return Entry{}.allows(m)
}

// matchEntryPath matches literal rule paths by prefix and glob rule paths against the relative path, its ancestor prefixes, and each segment.
func matchEntryPath(rawPath, rel string) bool {
	ep := normalizeWorkspaceRelativePath(rawPath)
	if ep == "" || rel == ep || strings.HasPrefix(rel, ep+"/") {
		return true
	}
	if !strings.ContainsAny(ep, "*?[\\") {
		return false
	}
	for candidate := rel; ; {
		if ok, _ := path.Match(ep, candidate); ok {
			return true
		}
		i := strings.LastIndexByte(candidate, '/')
		if i < 0 {
			break
		}
		candidate = candidate[:i]
	}
	for _, segment := range strings.Split(rel, "/") {
		if ok, _ := path.Match(ep, segment); ok {
			return true
		}
	}
	return false
}

// AllowsProjectRoot reports whether root is at or beneath one of the configured project roots.
func (c *Config) AllowsProjectRoot(root string) bool {
	root = filepath.Clean(root)
	if !filepath.IsAbs(root) {
		return false
	}
	sep := string(os.PathSeparator)
	for _, allowed := range c.projectRoots {
		allowed = filepath.Clean(allowed)
		if root == allowed || strings.HasPrefix(root, allowed+sep) {
			return true
		}
	}
	return false
}

// The input path must be a relative path.
func normalizeWorkspaceRelativePath(p string) string {
	p = strings.TrimSpace(p)
	if filepath.IsAbs(p) {
		panic(fmt.Sprintf("%q must be a relative path", p))
	}
	p = path.Clean(p)
	if p == "." {
		return ""
	}
	return p
}

type fsFile struct {
	TargetHome string `yaml:"target_home"`
}

type targetsFile struct {
	Targets map[string]string `yaml:"targets"`
}

type rawRule struct {
	Path    string `yaml:"path"`
	Read    *bool  `yaml:"read"`
	Write   *bool  `yaml:"write"`
	Execute *bool  `yaml:"execute"`
}

type presetFile struct {
	Permissions []rawRule `yaml:"permissions"`
}

type projectRootsFile struct {
	ProjectRoots []string `yaml:"project_roots"`
}

func loadPresets(dir string) (map[string]*Policy, error) {
	presetsDir := filepath.Join(dir, "presets")
	files, err := os.ReadDir(presetsDir)
	if err != nil {
		return nil, fmt.Errorf("policy: read %s: %w", presetsDir, err)
	}

	presets := make(map[string]*Policy, len(files))
	for _, file := range files {
		name := file.Name()
		filePath := filepath.Join(presetsDir, name)
		var pf presetFile
		if err := decode(filePath, &pf); err != nil {
			return nil, fmt.Errorf("policy: parse %s: %w", filePath, err)
		}
		presets[strings.TrimSuffix(name, ".yaml")] = policyFromRules(pf.Permissions)
	}
	return presets, nil
}

func policyFromRules(rules []rawRule) *Policy {
	entries := make([]Entry, 0, len(rules))
	for _, e := range rules {
		entries = append(entries, Entry{Path: e.Path, Read: e.Read, Write: e.Write, Execute: e.Execute})
	}
	return &Policy{entries: entries}
}

func decode(filePath string, out any) error {
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return err
	}
	return yaml.Unmarshal(raw, out)
}

// Resolve maps an untrusted session target to its preset name and policy.
func (c *Config) Resolve(target string) (preset string, p *Policy, ok bool) {
	preset, ok = c.targets[target]
	if !ok {
		return "", nil, false
	}
	p, ok = c.presets[preset]
	if !ok {
		return "", nil, false
	}
	return preset, p, true
}

// PresetNames returns the loaded preset names in sorted order.
func (c *Config) PresetNames() []string {
	names := make([]string, 0, len(c.presets))
	for name := range c.presets {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
