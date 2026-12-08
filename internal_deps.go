//go:build tools

// Package tools pins dependencies that backends in this module use, so
// parallel work on separate packages never needs to edit go.mod.
package tools

import (
	_ "github.com/dhowden/tag"
	_ "golang.org/x/image/draw"
	_ "modernc.org/sqlite"
)
