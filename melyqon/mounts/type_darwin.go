//go:build darwin && !ios

package mounts

import _ "github.com/rclone/rclone/cmd/nfsmount"

const defaultType = "nfsmount"
