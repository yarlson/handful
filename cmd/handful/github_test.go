package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestPollGitHubLogsAFailedPollAndStopsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var logged bytes.Buffer
	polls := 0
	poll := func(context.Context) error {
		polls++
		if polls == 3 {
			cancel()
			return context.Canceled
		}
		return errors.New("database is locked")
	}
	pollGitHub(ctx, poll, time.Millisecond, slog.New(slog.NewTextHandler(&logged, nil)))

	if polls != 3 {
		t.Errorf("polls = %d, want 3", polls)
	}
	if got := strings.Count(logged.String(), `msg="poll GitHub" err="database is locked"`); got != 2 {
		t.Errorf("logged failures = %d, want 2 (none after the context ended):\n%s", got, logged.String())
	}
}
