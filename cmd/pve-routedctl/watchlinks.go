package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os/signal"
	"syscall"

	"github.com/akam1o/pve-routed/internal/events"
)

func cmdWatchLinks(args []string) error {
	fs := flag.NewFlagSet("watch-links", flag.ContinueOnError)
	pattern := fs.String("pattern", "", "TAP name regex with VMID/NIC capture groups")
	duration := fs.Duration("duration", 0, "stop after this duration (0 = until signal)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx := context.Background()
	var cancel context.CancelFunc
	if *duration > 0 {
		ctx, cancel = context.WithTimeout(ctx, *duration)
	} else {
		ctx, cancel = signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	}
	defer cancel()

	err := events.WatchLinks(ctx, *pattern, func(ev events.LinkEvent) {
		switch ev.Kind {
		case events.LinkEventNew, events.LinkEventDelete:
			fmt.Printf("kind=%s vmid=%d nic=%d name=%s index=%d up=%v master=%d\n",
				ev.Kind, ev.TAP.VMID, ev.TAP.NIC, ev.Name, ev.Index, ev.Up, ev.MasterIndex)
		default:
			if ev.Err != nil {
				fmt.Printf("kind=%s error=%v\n", ev.Kind, ev.Err)
			} else {
				fmt.Printf("kind=%s\n", ev.Kind)
			}
		}
	})
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}
