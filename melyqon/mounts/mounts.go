//go:build (linux && !android) || (darwin && !ios) || windows

// Package mounts registers the desktop drive-mount provider.
//
//	Windows  cmount   (WinFsp, installed by the Melyqon installer)
//	macOS    nfsmount (built-in NFS client: no kernel extension, no macFUSE)
//	Linux    mount    (FUSE via fusermount3, present on mainstream desktops)
package mounts

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/rclone/rclone/cmd/mountlib"
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/melyqon/core"
	"github.com/rclone/rclone/vfs/vfscommon"
)

func init() { core.RegisterMountProvider(&provider{live: map[string]*live{}}) }

type live struct {
	mnt  *mountlib.MountPoint
	typ  string
	done chan struct{}
}

type provider struct {
	mu   sync.Mutex
	live map[string]*live
}

func (p *provider) Type() string { return defaultType }

func (p *provider) Start(ctx context.Context, f fs.Fs, mountPoint string, o core.MountOptions) (string, error) {
	typ, fn := mountlib.ResolveMountMethod(defaultType)
	if fn == nil {
		return "", fmt.Errorf("mount type %q is not available in this build (is WinFsp / FUSE installed?)", defaultType)
	}
	if mountPoint == "" {
		mountPoint = defaultMountPoint()
	}
	if runtime.GOOS != "windows" {
		if err := os.MkdirAll(mountPoint, 0o755); err != nil {
			return "", err
		}
	}

	vopt := vfscommon.Opt
	vopt.ReadOnly = o.ReadOnly
	vopt.DirCacheTime = fs.Duration(5 * time.Minute)
	vopt.ChunkSize = 16 << 20 // big sequential reads = fast video
	vopt.ChunkSizeLimit = 128 << 20
	vopt.ReadAhead = 64 << 20
	vopt.WriteBack = fs.Duration(5 * time.Second)
	vopt.CachePollInterval = fs.Duration(30 * time.Second)
	vopt.CacheMinFreeSpace = 2 << 30 // never fill the user's disk
	switch o.CacheMode {
	case "full":
		vopt.CacheMode = vfscommon.CacheModeFull
		vopt.CacheMaxSize = fs.SizeSuffix(max64(o.CacheMaxSize, 1<<30))
		vopt.CacheMaxAge = fs.Duration(2 * time.Hour)
	default:
		// "writes": reads stream through memory; disk is used only for files
		// being written, and is released shortly after they are uploaded.
		vopt.CacheMode = vfscommon.CacheModeWrites
		vopt.CacheMaxSize = fs.SizeSuffix(max64(o.CacheMaxSize, 2<<30))
		vopt.CacheMaxAge = fs.Duration(10 * time.Minute)
	}

	mopt := mountlib.Opt
	mopt.VolumeName = o.VolumeName
	mopt.NetworkMode = true   // Windows: shows as a normal drive, faster metadata
	mopt.NoAppleDouble = true // no ._ files on macOS
	mopt.NoAppleXattr = true
	mopt.AttrTimeout = fs.Duration(10 * time.Second)

	m := mountlib.NewMountPoint(fn, mountPoint, f, &mopt, &vopt)
	m.Ctx = ctx
	if _, err := m.Mount(); err != nil {
		return "", err
	}
	actual := m.MountPoint
	l := &live{mnt: m, typ: typ, done: make(chan struct{})}
	p.mu.Lock()
	p.live[actual] = l
	p.mu.Unlock()
	go func() {
		_ = m.Wait()
		p.mu.Lock()
		delete(p.live, actual)
		p.mu.Unlock()
		close(l.done)
	}()
	return actual, nil
}

func (p *provider) Stop(mountPoint string) error {
	p.mu.Lock()
	l := p.live[mountPoint]
	p.mu.Unlock()
	if l == nil {
		return errors.New("not mounted: " + mountPoint)
	}
	if err := l.mnt.Unmount(); err != nil {
		return err
	}
	select {
	case <-l.done:
	case <-time.After(10 * time.Second):
	}
	return nil
}

func (p *provider) StopAll() {
	p.mu.Lock()
	var pts []string
	for k := range p.live {
		pts = append(pts, k)
	}
	p.mu.Unlock()
	for _, k := range pts {
		_ = p.Stop(k)
	}
}

func (p *provider) List() []core.MountInfo {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := []core.MountInfo{}
	for k, l := range p.live {
		out = append(out, core.MountInfo{MountPoint: k, Type: l.typ})
	}
	return out
}

func defaultMountPoint() string {
	if runtime.GOOS == "windows" {
		return "*" // first free drive letter
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Melyqon Cloud Storage")
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
