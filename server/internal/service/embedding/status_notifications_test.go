package embedding_test

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"qingqiu-world-server/internal/dops"
	"qingqiu-world-server/internal/model"
	notificationrouter "qingqiu-world-server/internal/notification/router"
	"qingqiu-world-server/internal/realtime"
	"qingqiu-world-server/internal/service/embedding"
	"qingqiu-world-server/internal/service/kb"
)

type progressBarrierStore struct {
	observedKBStorage
	holdChunk int64
	resume    <-chan struct{}
}

func (s progressBarrierStore) Matches(ctx context.Context, kbID, configID, chunkID int64, fingerprint string, dimension int) (bool, error) {
	if chunkID == s.holdChunk {
		select {
		case <-s.resume:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	return s.EmbeddingStorage.Matches(ctx, kbID, configID, chunkID, fingerprint, dimension)
}

func TestEmbeddingSwitchNotificationsCarryProgressAndTerminalStatus(t *testing.T) {
	var calls atomic.Int64
	provider := recoveryProvider(t, &calls)
	_, _, a, b, _, chunks := prepareRecovery(t, provider.URL, 2)
	person, err := dops.CreateHumanPerson("Notification fixture", "")
	requireRecovery(t, err)
	hub := realtime.NewHub()
	subscriber := hub.Subscribe(person.ID)
	defer subscriber.Close()
	resumeChunk := make(chan struct{})
	resumeCleanup := make(chan struct{})
	store := progressBarrierStore{
		holdChunk: chunks[1].ID, resume: resumeChunk,
		observedKBStorage: observedKBStorage{clean: func(ctx context.Context, kbID, configID int64) error {
			select {
			case <-resumeCleanup:
				return (kb.EmbeddingStorage{}).Clean(ctx, kbID, configID)
			case <-ctx.Done():
				return ctx.Err()
			}
		}},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		embedding.Run(ctx, store, notificationrouter.New(hub))
	}()
	defer func() { cancel(); <-done }()
	task, err := embedding.Activate(ctx, b.ID)
	requireRecovery(t, err)

	waitStatus := func(label string, matches func(embedding.Status) bool) embedding.Status {
		t.Helper()
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		for {
			select {
			case frame := <-subscriber.Notifications():
				if frame.Type != realtime.NotificationEmbeddingSwitchUpdated {
					t.Fatalf("unexpected notification %q", frame.Type)
				}
				var status embedding.Status
				requireRecovery(t, json.Unmarshal(frame.Data, &status))
				if frame.ResourceID != status.TaskID {
					t.Fatalf("notification resource %d differs from task %d", frame.ResourceID, status.TaskID)
				}
				if matches(status) {
					return status
				}
			case <-timer.C:
				t.Fatalf("missing %s snapshot", label)
			}
		}
	}
	waitStatus("partial progress", func(s embedding.Status) bool {
		return s.TaskID == task.ID && s.Phase == model.EmbeddingBuilding && s.ActiveConfigID == a.ID &&
			s.TargetConfigID == b.ID && !s.Enumerating && s.Total == 2 && s.Completed == 1
	})
	close(resumeChunk)
	waitStatus("published and cleaning", func(s embedding.Status) bool {
		return s.TaskID == task.ID && s.Phase == model.EmbeddingCleaning && s.ActiveConfigID == b.ID
	})
	close(resumeCleanup)
	terminal := waitStatus("cleanup finished", func(s embedding.Status) bool {
		return s.TaskID == 0 && s.ActiveConfigID == b.ID
	})
	status, err := embedding.GetStatus(ctx)
	requireRecovery(t, err)
	if terminal != status {
		t.Fatalf("last notification differs from the current HTTP status snapshot: push=%+v get=%+v", terminal, status)
	}
}
