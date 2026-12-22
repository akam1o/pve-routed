//go:build !linux

package events

import (
	"context"
	"errors"
)

func ProcessStartTime(int) (uint64, error) {
	return 0, errors.New("pidfd/process start time is only supported on Linux")
}

func WatchProcessExit(context.Context, int, func()) error {
	return errors.New("pidfd is only supported on Linux")
}
