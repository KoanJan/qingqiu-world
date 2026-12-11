package embedding

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"time"

	"qingqiu-world-server/internal/model"

	"gorm.io/gorm"
)

type gateWaitContext struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

func (c *gateWaitContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

func TestPublicationAdmitsWaitingRequestWithNewConfigAndRejectsLateCancel(t *testing.T) {
	db := embeddingTestDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	a, b := servingAndCandidate(t, db, "http://unused.invalid")
	_, release, err := Begin(ctx)
	mustEmbedding(t, err)
	defer release()
	task, err := Activate(ctx, b.ID)
	mustEmbedding(t, err)
	published := make(chan struct{})
	var publishErr error
	go func() {
		defer close(published)
		publishErr = publish(ctx, task, emptyKB{})
	}()
	defer func() {
		cancel()
		<-published
	}()
	waitEmbedding(t, func() bool {
		gate.Lock()
		defer gate.Unlock()
		return gate.closed
	})
	waiter := &gateWaitContext{Context: ctx, waiting: make(chan struct{})}
	acquired := make(chan int64, 1)
	go func() {
		pinned, done, err := Begin(waiter)
		defer done()
		if err != nil {
			acquired <- 0
			return
		}
		acquired <- ConfigID(pinned)
	}()
	select {
	case <-waiter.waiting:
	case <-ctx.Done():
		t.Fatal("request never reached the closed publication gate")
	}
	if ActiveConfigID() != a.ID {
		t.Fatal("old scope was still held when candidate became active")
	}
	release()
	select {
	case got := <-acquired:
		if got != b.ID {
			t.Fatalf("waiting request acquired configuration %d, want %d", got, b.ID)
		}
	case <-ctx.Done():
		t.Fatal("publication did not reopen gate")
	}
	<-published
	mustEmbedding(t, publishErr)
	if err := Cancel(ctx, task.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("cancellation after publication: %v", err)
	}
	status, err := GetStatus(ctx)
	mustEmbedding(t, err)
	if status.ActiveConfigID != b.ID || status.Phase != model.EmbeddingCleaning {
		t.Fatalf("late cancellation changed durable publication: %+v", status)
	}
}

func TestFrozenConfigurationAndSoftDeletion(t *testing.T) {
	db := embeddingTestDB(t)
	ctx := context.Background()
	a, b := servingAndCandidate(t, db, "http://unused.invalid")
	task, err := Activate(ctx, b.ID)
	mustEmbedding(t, err)
	for _, id := range []int64{a.ID, b.ID} {
		if err := DeleteConfiguration(ctx, id); !errors.Is(err, ErrConflict) {
			t.Fatalf("deleted serving or candidate config %d: %v", id, err)
		}
	}
	mustEmbedding(t, Cancel(ctx, task.ID))
	for {
		_, current, err := currentTask(db)
		mustEmbedding(t, err)
		if current.ID == 0 {
			break
		}
		mustEmbedding(t, clean(ctx, current, emptyKB{}))
	}
	params := ConfigFields{BaseURL: b.BaseURL, ModelID: b.ModelID, Name: "After cancellation"}
	if _, err := SaveConfiguration(ctx, b.ID, params); !errors.Is(err, ErrConflict) {
		t.Fatalf("previous candidate became editable: %v", err)
	}
	mustEmbedding(t, DeleteConfiguration(ctx, b.ID))
	var deleted model.EmbeddingConfig
	mustEmbedding(t, db.First(&deleted, b.ID).Error)
	if !deleted.Deleted || !deleted.Frozen {
		t.Fatalf("soft deletion lost identity or freeze: id=%d, deleted=%v, frozen=%v", deleted.ID, deleted.Deleted, deleted.Frozen)
	}
	if _, err := Activate(ctx, b.ID); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("activation accepted deleted configuration: %v", err)
	}
}

func TestProbeCannotVerifyEditedParameters(t *testing.T) {
	db := embeddingTestDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	oldCalled := make(chan struct{})
	unblock := make(chan struct{})
	var releaseOld sync.Once
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Model string
			Input []string
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
			return
		}
		if payload.Model == "old" {
			select {
			case <-oldCalled:
			default:
				close(oldCalled)
			}
			select {
			case <-unblock:
			case <-r.Context().Done():
				return
			}
		}
		rows := make([]map[string]any, len(payload.Input))
		for i := range rows {
			rows[i] = map[string]any{"index": i, "embedding": []float32{1, 0}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": rows})
	}))
	defer provider.Close()
	defer releaseOld.Do(func() { close(unblock) })
	config := model.EmbeddingConfig{BaseURL: provider.URL, ModelID: "old", ProbeStatus: model.EmbeddingUnprobed}
	mustEmbedding(t, db.Create(&config).Error)
	oldResult, newResult := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := ProbeConfiguration(ctx, config.ID)
		oldResult <- err
	}()
	select {
	case <-oldCalled:
	case <-ctx.Done():
		t.Fatal("old probe did not start")
	}
	go func() {
		_, err := SaveConfiguration(ctx, config.ID, ConfigFields{BaseURL: provider.URL, ModelID: "new", Name: "Replacement"})
		newResult <- err
	}()
	waitEmbedding(t, func() bool {
		var current model.EmbeddingConfig
		return db.First(&current, config.ID).Error == nil && current.ModelID == "new" &&
			current.EmbeddingDimension == 0 && current.ProbeStatus == model.EmbeddingUnprobed
	})
	releaseOld.Do(func() { close(unblock) })
	if err := <-oldResult; !errors.Is(err, ErrConflict) {
		t.Fatalf("old probe result after edit: %v", err)
	}
	mustEmbedding(t, <-newResult)
	var saved model.EmbeddingConfig
	mustEmbedding(t, db.First(&saved, config.ID).Error)
	if saved.ModelID != "new" || saved.EmbeddingDimension != 2 || saved.ProbeStatus != model.EmbeddingProbePassed {
		t.Fatalf("current probe did not verify the edit: %s, %d, %d", saved.ModelID, saved.EmbeddingDimension, saved.ProbeStatus)
	}
}

func TestProbeRejectsInvalidIndexAndExplicitDimension(t *testing.T) {
	for _, test := range []struct {
		name     string
		size     int
		badIndex bool
	}{{"invalid response index", 2, true}, {"provider ignores requested dimensions", 3, false}, {"invalid requested size", 0, false}} {
		t.Run(test.name, func(t *testing.T) {
			embeddingTestDB(t)
			var sizes []int
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var input struct {
					Dimensions int
					Input      []string
				}
				if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
					t.Error(err)
					return
				}
				sizes = append(sizes, input.Dimensions)
				data := make([]map[string]any, len(input.Input))
				for i := range data {
					index := i
					if test.badIndex {
						index = len(input.Input)
					}
					data[i] = map[string]any{"index": index, "embedding": []float32{1, 0}}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
			}))
			defer provider.Close()
			config, err := SaveConfiguration(context.Background(), 0, ConfigFields{
				BaseURL: provider.URL, ModelID: "fixture", Name: "Fixture", RequestedDimensions: &test.size,
			})
			provider.Close()
			if test.size == 0 {
				if !errors.Is(err, ErrInvalidConfig) || len(sizes) != 0 {
					t.Fatalf("invalid config sent a probe or accepted: %v, sizes=%v", err, sizes)
				}
				return
			}
			if err != nil || config.EmbeddingDimension != 0 || config.ProbeStatus != model.EmbeddingProbeFailed ||
				config.ProbeError.Message == "" {
				t.Fatalf("mismatched response verified config: configuration %d, err=%v", config.ID, err)
			}
			wantRequests := []int{test.size}
			if !reflect.DeepEqual(sizes, wantRequests) {
				t.Fatalf("requests used dimensions %v, want %v", sizes, wantRequests)
			}
		})
	}
}

func servingAndCandidate(t *testing.T, db *gorm.DB, endpoint string) (model.EmbeddingConfig, model.EmbeddingConfig) {
	t.Helper()
	a := model.EmbeddingConfig{Name: "A", BaseURL: endpoint, ModelID: "a", EmbeddingDimension: 2, ProbeStatus: model.EmbeddingProbePassed, Frozen: true}
	b := model.EmbeddingConfig{Name: "B", BaseURL: endpoint, ModelID: "b", EmbeddingDimension: 2, ProbeStatus: model.EmbeddingProbePassed}
	mustEmbedding(t, db.Create(&a).Error)
	mustEmbedding(t, db.Create(&b).Error)
	mustEmbedding(t, db.Model(&model.EmbeddingSettings{}).Where("id=1").Update("active_config_id", a.ID).Error)
	mustEmbedding(t, Restore())
	return a, b
}

func mustEmbedding(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
