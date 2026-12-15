//go:build windows

package mounts

import _ "github.com/rclone/rclone/cmd/cmount" // needs build tag "cmount" + CGO (see CI)

const defaultType = "cmount"
