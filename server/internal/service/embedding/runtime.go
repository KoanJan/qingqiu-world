package embedding

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"qingqiu-world-server/internal/database"
	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/service/llm"
)

var ErrUnconfigured = errors.New("embedding configuration is not active")

const defaultBatchSize = 1

type operation struct {
	configID   int64 // Vector namespace, zero for the legacy configuration.
	providerID int64 // Saved configuration that supplies the client.
	client     *llm.EmbeddingService
}

type operationKey struct{}

var gate = struct {
	sync.Mutex
	active              operation
	initialized, closed bool
	inFlight            int
	changed             chan struct{}
}{changed: make(chan struct{})}

func clientFor(config model.EmbeddingConfig) *llm.EmbeddingService {
	return llm.NewEmbeddingClient(config.BaseURL, config.APIKey, config.ModelID,
		config.RequestedDimensions, config.EmbeddingDimension)
}

// ValidateServingConfiguration checks the same references as Restore without
// changing application state or starting any workers.
func ValidateServingConfiguration() error {
	_, _, err := servingConfiguration()
	return err
}

func servingConfiguration() (model.EmbeddingSettings, model.EmbeddingConfig, error) {
	var settings model.EmbeddingSettings
	var config model.EmbeddingConfig
	if err := database.DB.First(&settings, 1).Error; err != nil {
		return settings, config, err
	}
	if id := settings.ServingConfigID(); id != 0 {
		if err := database.DB.Where("deleted = ?", false).First(&config, id).Error; err != nil {
			return settings, config, err
		}
		if !config.Frozen || (settings.ActiveConfigID != 0 && config.EmbeddingDimension <= 0) {
			return settings, config, errors.New("invalid active embedding configuration")
		}
	}
	return settings, config, nil
}

// Restore loads the durable active reference before business workers start.
func Restore() error {
	settings, config, err := servingConfiguration()
	if err != nil {
		return err
	}
	var active operation
	if config.ID != 0 {
		active.configID = settings.ActiveConfigID
		active.providerID = config.ID
		if settings.ActiveConfigID == 0 {
			// The legacy namespace contains vectors from before verification.
			active.client = llm.NewEmbeddingService(config.BaseURL, config.APIKey, config.ModelID, 0)
		} else {
			active.client = clientFor(config)
		}
	}
	if err := database.DB.Model(&model.EmbeddingRebuildItem{}).
		Where("task_id = ? AND state = ?", settings.ActiveSwitchTaskID, model.EmbeddingRunning).
		Update("state", model.EmbeddingPending).Error; err != nil {
		return err
	}
	gate.Lock()
	gate.initialized = true
	gate.active = active
	gate.Unlock()
	return nil
}

// Available reports whether vector operations have an active provider.
func Available() bool {
	gate.Lock()
	defer gate.Unlock()
	return gate.active.client != nil
}

// Begin pins one configuration for an entire operation. Nested calls reuse the
// same permit, including when the cutover is waiting on the outer operation.
func Begin(ctx context.Context) (context.Context, func(), error) {
	if _, ok := ctx.Value(operationKey{}).(operation); ok {
		return ctx, func() {}, nil
	}
	for {
		if err := ctx.Err(); err != nil {
			return ctx, func() {}, err
		}
		gate.Lock()
		if !gate.closed {
			current := gate.active
			gate.inFlight++
			gate.Unlock()
			var once sync.Once
			return context.WithValue(ctx, operationKey{}, current), func() {
				once.Do(func() {
					gate.Lock()
					gate.inFlight--
					if gate.inFlight == 0 {
						signalLocked()
					}
					gate.Unlock()
				})
			}, nil
		}
		changed := gate.changed
		gate.Unlock()
		select {
		case <-ctx.Done():
			return ctx, func() {}, ctx.Err()
		case <-changed:
		}
	}
}

func signalLocked() {
	close(gate.changed)
	gate.changed = make(chan struct{})
}

func closeAndDrain(ctx context.Context) bool {
	gate.Lock()
	gate.closed = true
	for gate.inFlight > 0 {
		changed := gate.changed
		gate.Unlock()
		select {
		case <-ctx.Done():
			openGate(nil)
			return false
		case <-changed:
		}
		gate.Lock()
	}
	gate.Unlock()
	return true
}

func openGate(active *operation) {
	gate.Lock()
	defer gate.Unlock()
	if active != nil {
		gate.active = *active
	}
	gate.closed = false
	signalLocked()
}

// ConfigID is the namespace for a vector store operation using this context.
func ConfigID(ctx context.Context) int64 {
	current, _ := ctx.Value(operationKey{}).(operation)
	return current.configID
}

// Managed reports whether the production runtime has loaded its persistent settings.
func Managed() bool {
	gate.Lock()
	defer gate.Unlock()
	return gate.initialized
}

// Embed generates vectors in input order with the provider pinned to this
// operation. It reads the mutable batch size once per multi-text call.
// Callers initialized independently of the server use the optional client.
func Embed(ctx context.Context, texts []string, fallback *llm.EmbeddingService) ([][]float32, error) {
	ctx, release, err := Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	current := ctx.Value(operationKey{}).(operation)
	if current.client == nil && !Managed() {
		current.client = fallback
	}
	if current.client == nil {
		return nil, ErrUnconfigured
	}
	if len(texts) <= 1 {
		return current.client.Embed(ctx, texts)
	}

	batchSize := defaultBatchSize
	if current.providerID != 0 {
		var config model.EmbeddingConfig
		if err := database.DB.WithContext(ctx).Select("batch_size").First(&config, current.providerID).Error; err != nil {
			return nil, fmt.Errorf("load batch size for embedding configuration %d: %w", current.providerID, err)
		}
		batchSize = config.BatchSize
		if err := validateBatchSize(batchSize); err != nil {
			return nil, err
		}
	}

	vectors := make([][]float32, 0, len(texts))
	for batch := range slices.Chunk(texts, batchSize) {
		results, err := current.client.Embed(ctx, batch)
		if err != nil {
			return nil, fmt.Errorf("embedding batch starting at input %d: %w", len(vectors), err)
		}
		vectors = append(vectors, results...)
	}
	return vectors, nil
}

// EmbedSingle generates a vector with the provider pinned to this operation.
func EmbedSingle(ctx context.Context, text string, fallback *llm.EmbeddingService) ([]float32, error) {
	vectors, err := Embed(ctx, []string{text}, fallback)
	if err != nil {
		return nil, err
	}
	return vectors[0], nil
}

const cutoverTimeout = 2 * time.Second

// ActiveConfigID returns the published vector namespace for index lifecycle work.
func ActiveConfigID() int64 {
	gate.Lock()
	defer gate.Unlock()
	return gate.active.configID
}
