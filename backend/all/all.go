// Package all imports the backends that ship in Melyqon Cloud Storage.
//
// The upstream rclone-extra file imported 70+ cloud providers, which made the
// binary ~60 MB and cost RAM at start-up (every backend registers itself in
// init). Melyqon needs exactly three:
//
//	terabox  the storage
//	crypt    zero-knowledge encryption of names and contents
//	local    upload sources / download targets
package all

import (
	// Active file systems
	_ "github.com/rclone/rclone/backend/crypt"
	_ "github.com/rclone/rclone/backend/local"
	_ "github.com/rclone/rclone/backend/terabox"
)
