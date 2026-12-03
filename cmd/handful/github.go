package main

import (
	"context"
	"log/slog"
	"time"
)

// githubTick is how often the server checks for GitHub polls that are due. Each repository's
// own wait between polls is at least the interval GitHub asks for.
const githubTick = 10 * time.Second

// pollGitHub calls poll now and then every tick until ctx ends.
func pollGitHub(ctx context.Context, poll func(context.Context) error, tick time.Duration, log *slog.Logger) {
	ticker := time.NewTicker(tick)
	defer ticker.Stop()
	for {
		if err := poll(ctx); err != nil && ctx.Err() == nil {
			log.Error("poll GitHub", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
