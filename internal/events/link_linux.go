//go:build linux

package events

import (
	"context"
	"fmt"
	"time"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

// WatchLinks subscribes to rtnetlink link notifications read-only. It emits
// events for matching TAP names and Resync/Incomplete events for health.
func WatchLinks(ctx context.Context, pattern string, onEvent func(LinkEvent)) error {
	if _, _, err := ParseTAPName("", pattern); err != nil {
		return err
	}
	backoff := 100 * time.Millisecond
	for {
		err := watchLinksOnce(ctx, pattern, onEvent)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		onEvent(LinkEvent{Kind: LinkEventIncomplete, Err: err})
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
		if backoff < 5*time.Second {
			backoff *= 2
			if backoff > 5*time.Second {
				backoff = 5 * time.Second
			}
		}
	}
}

func watchLinksOnce(ctx context.Context, pattern string, onEvent func(LinkEvent)) error {
	done := make(chan struct{})
	defer close(done)

	updates := make(chan netlink.LinkUpdate, 512)
	errCh := make(chan error, 16)
	opts := netlink.LinkSubscribeOptions{
		ErrorCallback: func(err error) {
			select {
			case errCh <- err:
			default:
			}
		},
		ReceiveBufferSize:      1 << 20,
		ReceiveBufferForceSize: true,
	}
	if err := netlink.LinkSubscribeWithOptions(updates, done, opts); err != nil {
		return err
	}

	// Enumerate after subscribing so notifications during the dump are not
	// lost.
	links, err := netlink.LinkList()
	if err != nil {
		return err
	}
	byIndex := map[int]string{}
	for _, l := range links {
		attrs := l.Attrs()
		if attrs == nil {
			continue
		}
		byIndex[attrs.Index] = attrs.Name
		if tap, ok, _ := ParseTAPName(attrs.Name, pattern); ok {
			onEvent(LinkEvent{
				Kind: LinkEventNew, TAP: tap, Name: attrs.Name, Index: attrs.Index,
				Up: attrs.Flags&unix.IFF_UP != 0, MasterIndex: attrs.MasterIndex,
			})
		}
	}
	onEvent(LinkEvent{Kind: LinkEventResync})

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-errCh:
			if err != nil {
				return err
			}
		case u, ok := <-updates:
			if !ok {
				return fmt.Errorf("netlink link subscription closed")
			}
			name := ""
			master := 0
			up := false
			if u.Link != nil {
				if attrs := u.Link.Attrs(); attrs != nil {
					name = attrs.Name
					master = attrs.MasterIndex
					up = attrs.Flags&unix.IFF_UP != 0
				}
			}
			index := int(u.Index)
			if name == "" {
				name = byIndex[index]
			}
			if name == "" {
				continue
			}
			kind := LinkEventNew
			if u.Header.Type == unix.RTM_DELLINK {
				kind = LinkEventDelete
				delete(byIndex, index)
			} else {
				byIndex[index] = name
			}
			tap, ok, _ := ParseTAPName(name, pattern)
			if !ok {
				continue
			}
			onEvent(LinkEvent{
				Kind: kind, TAP: tap, Name: name, Index: index,
				Up: up, MasterIndex: master,
			})
		}
	}
}
