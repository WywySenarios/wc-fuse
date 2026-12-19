package policy

import "sync"

// We hold the policy behind RWMutex so configuration updates can safely go through without a restart.
type Store struct {
	mu sync.RWMutex
	p  *Policy
}

// NewStore wraps p.
func NewStore(p *Policy) *Store { return &Store{p: p} }

// Current returns the policy in force. s must be non-nil.
func (s *Store) Current() *Policy {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.p
}

// Replace swaps in a freshly loaded policy.
func (s *Store) Replace(p *Policy) {
	s.mu.Lock()
	s.p = p
	s.mu.Unlock()
}

// Registry owns the live configuration and one reloadable store per preset.
type Registry struct {
	mu     sync.RWMutex
	cfg    *Config
	stores map[string]*Store
}

// NewRegistry wraps cfg and creates a store for each preset.
func NewRegistry(cfg *Config) *Registry {
	stores := make(map[string]*Store, len(cfg.presets))
	for name, p := range cfg.presets {
		stores[name] = NewStore(p)
	}
	return &Registry{cfg: cfg, stores: stores}
}

// Resolve maps target to its live preset store.
func (r *Registry) Resolve(target string) (string, *Store, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	preset, _, ok := r.cfg.Resolve(target)
	if !ok {
		return "", nil, false
	}
	store, ok := r.stores[preset]
	if !ok {
		return "", nil, false
	}
	return preset, store, true
}

// AllowsProjectRoot reports whether root is at or beneath a configured project root.
func (r *Registry) AllowsProjectRoot(root string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.cfg.AllowsProjectRoot(root)
}

// Replace swaps in a freshly loaded configuration. Stores for removed presets
// switch to deny-all so existing mounts fail closed.
func (r *Registry) Replace(cfg *Config) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cfg = cfg
	for name, store := range r.stores {
		if p, ok := cfg.presets[name]; ok {
			store.Replace(p)
		} else {
			store.Replace(&Policy{})
		}
	}
	for name, p := range cfg.presets {
		if _, ok := r.stores[name]; !ok {
			r.stores[name] = NewStore(p)
		}
	}
}
