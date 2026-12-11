package embedding

import (
	"context"
	"time"

	applogger "qingqiu-world-server/internal/logger"
	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/notification"
)

const switchProgressInterval = time.Second

var switchStatusChanged = make(chan struct{}, 1)

func notifySwitchStatus() {
	select {
	case switchStatusChanged <- struct{}{}:
	default:
	}
}

// runSwitchNotifications reads committed snapshots in one goroutine so phase
// transitions can be sent while the worker is waiting for a provider response.
// A single ticker coalesces all progress writes, including source changes.
func runSwitchNotifications(ctx context.Context, publisher notification.Publisher) {
	ticker := time.NewTicker(switchProgressInterval)
	defer ticker.Stop()
	var last Status
	refreshPending := false
	refresh := func() {
		status, err := GetStatus(ctx)
		refreshPending = err != nil
		if err != nil {
			if ctx.Err() == nil {
				applogger.Error("Read embedding switch status for notification", "error", err)
			}
			return
		}
		if status != last {
			publisher.Publish(ctx, notification.EmbeddingSwitchChanged{Status: status})
			last = status
		}
	}
	refresh()
	for {
		select {
		case <-ctx.Done():
			return
		case <-switchStatusChanged:
			refresh()
		case <-ticker.C:
			if refreshPending || last.Phase == model.EmbeddingBuilding {
				refresh()
			}
		}
	}
}
