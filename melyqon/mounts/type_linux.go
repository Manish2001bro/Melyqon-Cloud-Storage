//go:build linux && !android

package mounts

import _ "github.com/rclone/rclone/cmd/mount"

const defaultType = "mount"
