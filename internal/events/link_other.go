//go:build !linux

package events

import (
	"context"
	"errors"
)

// WatchLinks is only available on Linux.
func WatchLinks(context.Context, string, func(LinkEvent)) error {
	return errors.New("rtnetlink link watcher is only supported on Linux")
}
