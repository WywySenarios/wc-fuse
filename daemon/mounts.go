package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"github.com/WywySenarios/wc-fuse/policy"
)

// MountServer is a running mounted filesystem.
type MountServer interface {
	Unmount() error
}

// Mounter starts and stops per-project workspace mounts.
type Mounter interface {
	Mount(target, mountpoint string, store *policy.Store) (MountServer, error)
}

type mountKey struct {
	projectRoot string
	preset      string
}

type mount struct {
	mountPoint string
	server     MountServer
	sessions   map[string]struct{} // session IDs holding the mount; guarded by the root mounting lock
}

// MountManager describes live mounts.
type MountManager struct {
	mounter   Mounter
	workspace string

	mu     sync.Mutex             // MountManager lock
	mounts map[mountKey]*mount    // keyed by (cleaned) project root and preset
	locks  map[string]*sync.Mutex // mounting locks, keyed by (cleaned) project root
}

// NewMountManager returns a manager mounting under workspace.
func NewMountManager(mounter Mounter, workspace string) *MountManager {
	return &MountManager{
		mounter:   mounter,
		workspace: workspace,
		mounts:    map[mountKey]*mount{},
		locks:     map[string]*sync.Mutex{},
	}
}

// lockFor returns the mounting lock for key and creates it if it does not already exist.
// It will try to obtain the mounter manager lock for reads and writes.
func (m *MountManager) lockFor(key string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	lock, ok := m.locks[key]
	if !ok {
		lock = &sync.Mutex{}
		m.locks[key] = lock
	}
	return lock
}

// MountHash is the stable mount directory name for a project root and preset.
func MountHash(projectRoot, preset string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(projectRoot) + "\x00" + preset))
	return hex.EncodeToString(sum[:])[:16]
}

// Mountpoint is the workspace path a project root mounts at for a preset.
func (m *MountManager) Mountpoint(projectRoot, preset string) string {
	return filepath.Join(m.workspace, MountHash(projectRoot, preset))
}

// Mount mounts projectRoot's workspace for preset if it is not already mounted and returns its mount point.
// Sessions with the same project root and preset share a mount; different presets get separate mounts.
// This method is effectively idempotent.
func (m *MountManager) Mount(sessionID, projectRoot, preset string, store *policy.Store) (string, error) {
	root := filepath.Clean(projectRoot)
	key := mountKey{projectRoot: root, preset: preset}

	lock := m.lockFor(root)
	lock.Lock()
	defer lock.Unlock()

	m.mu.Lock()
	existing, ok := m.mounts[key]
	m.mu.Unlock()
	if ok {
		existing.sessions[sessionID] = struct{}{}
		return existing.mountPoint, nil
	}

	mp := m.Mountpoint(root, preset)
	if err := os.MkdirAll(mp, 0o711); err != nil {
		return "", fmt.Errorf("create mount point %s: %w", mp, err)
	}
	srv, err := m.mounter.Mount(root, mp, store)
	if err != nil {
		return "", err
	}

	m.mu.Lock()
	m.mounts[key] = &mount{
		mountPoint: mp,
		server:     srv,
		sessions:   map[string]struct{}{sessionID: {}},
	}
	m.mu.Unlock()
	return mp, nil
}

// Unmount releases sessionID's hold on projectRoot's workspace mounts.
// It will also tear down a mount if no one is holding onto it anymore.
// An empty sessionID will be interpreted as a client panic and will force teardown of every preset mount for the root.
// This method is idempotent (i.e. Unmount on a non-existent mount will not do anything).
func (m *MountManager) Unmount(sessionID, projectRoot string) error {
	root := filepath.Clean(projectRoot)

	// A missing lock entry means Mount was never called for this root;
	// return without creating one.
	m.mu.Lock()
	lock, ok := m.locks[root]
	m.mu.Unlock()
	if !ok {
		return nil
	}

	lock.Lock()
	defer lock.Unlock()

	m.mu.Lock()
	keys := make([]mountKey, 0, len(m.mounts))
	for key := range m.mounts {
		if key.projectRoot == root {
			keys = append(keys, key)
		}
	}
	m.mu.Unlock()
	sort.Slice(keys, func(i, j int) bool { return keys[i].preset < keys[j].preset })

	var firstErr error
	for _, key := range keys {
		m.mu.Lock()
		existing, ok := m.mounts[key]
		m.mu.Unlock()
		if !ok {
			continue
		}

		if sessionID != "" {
			if _, held := existing.sessions[sessionID]; !held {
				continue
			}
			if len(existing.sessions) > 1 {
				delete(existing.sessions, sessionID)
				continue
			}
		}

		if err := existing.server.Unmount(); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}

		m.mu.Lock()
		delete(m.mounts, key)
		m.mu.Unlock()
	}
	return firstErr
}

// Get the number of unique mounts currently open.
func (m *MountManager) OpenMounts() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.mounts)
}
