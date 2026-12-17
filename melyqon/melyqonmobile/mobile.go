// Package melyqonmobile is the gomobile entry point used by the Android and
// iOS apps. It runs the same engine as the desktop sidecar, in-process, and
// exposes it through the same loopback HTTP API so the Flutter UI has exactly
// one client implementation on every platform.
//
// Build:
//
//	gomobile bind -target=android/arm64,android/arm -androidapi 24 -o melyqon.aar ./melyqon/melyqonmobile
//	gomobile bind -target=ios/arm64 -o Melyqonmobile.xcframework ./melyqon/melyqonmobile
package melyqonmobile

import (
	"context"
	"encoding/json"
	"sync"

	_ "github.com/rclone/rclone/backend/all"
	"github.com/rclone/rclone/melyqon/core"
)

var (
	mu     sync.Mutex
	server *core.Server
	cancel context.CancelFunc
)

// Start launches the engine (idempotent) and returns {"addr","token","version"}.
// dataDir must be the app's private storage directory.
func Start(dataDir string, version string) (string, error) {
	mu.Lock()
	defer mu.Unlock()
	if server == nil {
		core.Version = version
		var ctx context.Context
		ctx, cancel = context.WithCancel(context.Background())
		if err := core.Init(ctx, core.Options{DataDir: dataDir, MemoryLimitMB: 160, Transfers: 2, UploadThreads: 6}); err != nil {
			cancel()
			return "", err
		}
		s, err := core.Serve("127.0.0.1:0")
		if err != nil {
			cancel()
			return "", err
		}
		server = s
	}
	b, _ := json.Marshal(map[string]string{"addr": server.Addr, "token": server.Token, "version": core.Version})
	return string(b), nil
}

// Stop shuts the engine down and wipes keys from memory.
func Stop() {
	mu.Lock()
	defer mu.Unlock()
	if server == nil {
		return
	}
	core.Shutdown()
	_ = server.Close()
	cancel()
	server = nil
}
