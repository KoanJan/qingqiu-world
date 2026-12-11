package embedding

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"qingqiu-world-server/internal/database"
	"qingqiu-world-server/internal/migration/dev/unreleased/scripts"
	"qingqiu-world-server/internal/model"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

type emptyKB struct{}

func (emptyKB) Store(context.Context, int64, int64, int64, string, []float32) error { return nil }
func (emptyKB) Matches(context.Context, int64, int64, int64, string, int) (bool, error) {
	return false, nil
}
func (emptyKB) Clean(context.Context, int64, int64) error   { return nil }
func (emptyKB) CompleteLegacyVectorRecovery(*gorm.DB) error { return nil }
func (emptyKB) RequestHNSWBuild(int64)                      {}

func embeddingTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	dir := t.TempDir()
	db, err := gorm.Open(sqlite.Open(filepath.Join(dir, "embedding.db")+"?_txlock=immediate"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { sqlDB.Close() })
	if err = database.InitializeFreshAt(db, "0.1.21"); err != nil {
		t.Fatal(err)
	}
	if err = db.Transaction(func(tx *gorm.DB) error { return scripts.Convert5(tx, dir) }); err != nil {
		t.Fatal(err)
	}
	previous := database.DB
	database.DB = db
	t.Cleanup(func() {
		database.DB = previous
		gate.Lock()
		gate.active = operation{}
		gate.initialized = false
		gate.closed = false
		gate.Unlock()
	})
	if err = Restore(); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestSwitchChecksWorkAfterInflightSourceCommits(t *testing.T) {
	db := embeddingTestDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Model string
			Input []string
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		data := make([]map[string]any, len(input.Input))
		for i := range input.Input {
			vec := []float32{1, 0}
			if input.Model == "b" {
				vec = []float32{0, 1}
			}
			data[i] = map[string]any{"index": i, "embedding": vec}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer provider.Close()
	var a, b model.EmbeddingConfig
	for _, target := range []struct {
		name   string
		config *model.EmbeddingConfig
	}{{"a", &a}, {"b", &b}} {
		row, err := SaveConfiguration(ctx, 0, ConfigFields{BaseURL: provider.URL, ModelID: target.name, Name: target.name})
		if err != nil {
			t.Fatal(err)
		}
		*target.config = row
	}
	done := make(chan struct{})
	go func() { defer close(done); Run(ctx, emptyKB{}, nil) }()
	defer func() { cancel(); <-done }()
	if _, err := Activate(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	waitEmbedding(t, func() bool {
		s, err := GetStatus(ctx)
		return err == nil && s.ActiveConfigID == a.ID && s.TaskID == 0
	})
	old, release, err := Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if ConfigID(old) != a.ID {
		t.Fatal("operation did not pin A")
	}
	if _, err = Activate(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	waitEmbedding(t, func() bool { gate.Lock(); defer gate.Unlock(); return gate.closed })
	var daily model.DailyMemory
	err = db.Transaction(func(tx *gorm.DB) error {
		daily = model.DailyMemory{PersonID: 1, LocalDate: "2026-01-01", Summary: "late daily change", Embedding: []byte{}}
		if err := tx.Create(&daily).Error; err != nil {
			return err
		}
		return RecordSourceChange(tx, model.EmbeddingDailyMemory, daily.ID, 0, false)
	})
	if err != nil {
		t.Fatal(err)
	}
	release()
	waitEmbedding(t, func() bool {
		s, err := GetStatus(ctx)
		return err == nil && s.ActiveConfigID == b.ID && s.TaskID == 0
	})
	var vector model.DailyMemoryVector
	if err := db.Where("embedding_config_id=? AND daily_memory_id=?", b.ID, daily.ID).Take(&vector).Error; err != nil {
		t.Fatalf("published without the late operation: %v", err)
	}
	scoped, finish, err := Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer finish()
	if ConfigID(scoped) != b.ID {
		t.Fatal("new operation did not bind B")
	}
	result, err := EmbedSingle(scoped, "query", nil)
	if err != nil || len(result) != 2 || result[1] != 1 {
		t.Fatalf("query used wrong provider: %v, %v", result, err)
	}
	candidate, err := Activate(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	waitEmbedding(t, func() bool { gate.Lock(); defer gate.Unlock(); return gate.closed })
	if err := Cancel(ctx, candidate.ID); err != nil {
		t.Fatal(err)
	}
	finish()
	waitEmbedding(t, func() bool {
		s, err := GetStatus(ctx)
		return err == nil && s.ActiveConfigID == b.ID && s.TaskID == 0
	})
	if _, err := Activate(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	waitEmbedding(t, func() bool {
		s, err := GetStatus(ctx)
		return err == nil && s.ActiveConfigID == a.ID && s.TaskID == 0
	})
	var restored model.DailyMemoryVector
	if err := db.Where("embedding_config_id=? AND daily_memory_id=?", a.ID, daily.ID).Take(&restored).Error; err != nil {
		t.Fatalf("switching back did not rebuild the former configuration: %v", err)
	}
}

func TestProbePreservesProviderErrorAndRejectsDimensionDrift(t *testing.T) {
	embeddingTestDB(t)
	var fail atomic.Bool
	var drift atomic.Bool
	var calls atomic.Int64
	const response = "{\"error\":{\"message\":\"provider-specific failure\"}}\n"
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if fail.Load() {
			w.WriteHeader(422)
			_, _ = w.Write([]byte(response))
			return
		}
		var payload map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
			return
		}
		if _, included := payload["dimensions"]; included {
			t.Error("blank dimensions were sent")
		}
		var inputs []string
		_ = json.Unmarshal(payload["input"], &inputs)
		if len(inputs) != 1 {
			t.Errorf("probe sent %d inputs, want one", len(inputs))
		}
		data := make([]map[string]any, len(inputs))
		for i := range inputs {
			vector := []float32{1, 0}
			if drift.Load() {
				vector = append(vector, 1)
			}
			data[len(inputs)-i-1] = map[string]any{"index": i, "embedding": vector}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer provider.Close()
	ctx := context.Background()
	batchSize := 10
	config, err := SaveConfiguration(ctx, 0, ConfigFields{BaseURL: provider.URL, ModelID: "model", Name: "Fixture", BatchSize: &batchSize})
	if err != nil || config.EmbeddingDimension != 2 || calls.Load() != 1 {
		t.Fatalf("probe: %+v, %v", config, err)
	}
	drift.Store(true)
	checked, err := ProbeConfiguration(ctx, config.ID)
	if err != nil || checked.EmbeddingDimension != 2 || checked.ProbeStatus != model.EmbeddingProbeFailed ||
		checked.ProbeError.Message == "" || calls.Load() != 2 {
		t.Fatalf("drift changed verified configuration: %+v, %v", checked, err)
	}
	fail.Store(true)
	checked, err = ProbeConfiguration(ctx, config.ID)
	if err != nil || checked.ProbeStatus != model.EmbeddingProbeFailed || checked.ProbeError.Status != http.StatusUnprocessableEntity ||
		string(checked.ProbeError.Body) != response {
		t.Fatalf("failed to preserve upstream error: status %d, response %q, error %v", checked.ProbeError.Status, checked.ProbeError.Body, err)
	}
}

func waitEmbedding(t *testing.T, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(6 * time.Second)
	for !ready() {
		if time.Now().After(deadline) {
			t.Fatal("embedding switch did not reach the expected state")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
