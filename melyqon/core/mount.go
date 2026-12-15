package core

import (
	"context"
	"sync"

	"github.com/rclone/rclone/fs"
)

// MountOptions are the user-facing mount settings.
type MountOptions struct {
	CacheMode    string // "writes" (default, minimal disk) or "full" (fast re-reads, bounded)
	CacheMaxSize int64  // bytes; bounds disk use in "full" mode
	VolumeName   string
	ReadOnly     bool
}

// MountInfo describes a live mount.
type MountInfo struct {
	MountPoint string `json:"mountPoint"`
	Type       string `json:"type"`
}

// MountProvider is implemented per desktop OS in package melyqon/mounts.
// Mobile builds register none: iOS forbids FUSE and Android has no
// unprivileged FUSE, so mobile uses the DocumentsProvider / in-app browser.
type MountProvider interface {
	Type() string
	Start(ctx context.Context, f fs.Fs, mountPoint string, o MountOptions) (actual string, err error)
	Stop(mountPoint string) error
	StopAll()
	List() []MountInfo
}

var (
	mpMu sync.RWMutex
	mp   MountProvider
)

// RegisterMountProvider is called from the desktop mounts package.
func RegisterMountProvider(p MountProvider) {
	mpMu.Lock()
	mp = p
	mpMu.Unlock()
}

func mountProvider() MountProvider {
	mpMu.RLock()
	defer mpMu.RUnlock()
	return mp
}
