package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	applogger "qingqiu-world-server/internal/logger"
)

const embeddingTimeout = 45 * time.Second

// EmbeddingHTTPError preserves the upstream response for configuration diagnostics.
type EmbeddingHTTPError struct {
	Status int
	Body   []byte
}

func (e *EmbeddingHTTPError) Error() string {
	return fmt.Sprintf("embedding provider returned HTTP %d", e.Status)
}

// EmbeddingService uses a fixed provider configuration.
type EmbeddingService struct {
	client               *http.Client
	url, apiKey, modelID string
	requested, dim       int
}

// NewEmbeddingService constructs a client with the provider's default output dimension.
func NewEmbeddingService(baseURL, apiKey, modelID string, dim int) *EmbeddingService {
	return NewEmbeddingClient(baseURL, apiKey, modelID, 0, dim)
}

// NewEmbeddingClient separates the optional request parameter from the expected result size.
func NewEmbeddingClient(baseURL, apiKey, modelID string, requested, actual int) *EmbeddingService {
	if baseURL == "" {
		baseURL = "https://api.openai.com/v1"
	}
	return &EmbeddingService{
		client: &http.Client{Timeout: embeddingTimeout},
		url:    strings.TrimRight(baseURL, "/") + "/embeddings",
		apiKey: apiKey, modelID: modelID, requested: requested, dim: actual,
	}
}

// Embed generates one result per input in input order, including when the provider reorders its response.
func (es *EmbeddingService) Embed(ctx context.Context, texts []string) (_ [][]float32, err error) {
	if len(texts) == 0 {
		return nil, nil
	}
	body, err := json.Marshal(struct {
		Model      string   `json:"model"`
		Input      []string `json:"input"`
		Dimensions int      `json:"dimensions,omitempty"`
	}{es.modelID, texts, es.requested})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, es.url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if es.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+es.apiKey)
	}
	start := time.Now()
	var resp *http.Response
	defer func() {
		if err != nil {
			es.logFailure(req, resp, len(texts), time.Since(start), err)
		}
	}()
	resp, err = es.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("embedding request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, fmt.Errorf("read embedding provider error: %w", err)
		}
		return nil, &EmbeddingHTTPError{Status: resp.StatusCode, Body: raw}
	}
	var decoded struct {
		Data []struct {
			Index     *int      `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&decoded); err != nil {
		return nil, fmt.Errorf("decode embedding response: %w", err)
	}
	if len(decoded.Data) != len(texts) {
		return nil, fmt.Errorf("embedding response has %d vectors for %d inputs", len(decoded.Data), len(texts))
	}
	result := make([][]float32, len(texts))
	dimension := es.dim
	if dimension == 0 {
		dimension = es.requested
	}
	for _, entry := range decoded.Data {
		if entry.Index == nil || *entry.Index < 0 || *entry.Index >= len(result) || result[*entry.Index] != nil {
			return nil, fmt.Errorf("embedding response has a missing, duplicate, or invalid index")
		}
		if !isValidEmbedding(entry.Embedding) {
			return nil, fmt.Errorf("embedding %d is empty, zero, or non-finite", *entry.Index)
		}
		if dimension == 0 {
			dimension = len(entry.Embedding)
		}
		if len(entry.Embedding) != dimension {
			return nil, fmt.Errorf("embedding %d has dimension %d, expected %d", *entry.Index, len(entry.Embedding), dimension)
		}
		result[*entry.Index] = entry.Embedding
	}
	return result, nil
}

func (es *EmbeddingService) logFailure(req *http.Request, resp *http.Response, size int, elapsed time.Duration, err error) {
	var transport *url.Error
	if errors.As(err, &transport) {
		err = transport.Err
	}
	// Provider response bodies may echo keys or inputs. They are preserved for
	// the caller but excluded from the diagnostic log.
	fields := []any{"host", req.URL.Hostname(), "model_id", es.modelID, "batch_size", size, "elapsed_ms", elapsed.Milliseconds(), "error", err}
	if resp != nil {
		requestID := resp.Header.Get("X-Request-Id")
		if requestID == "" {
			requestID = resp.Header.Get("X-Dashscope-Request-Id")
		}
		fields = append(fields, "status", resp.StatusCode, "request_id", requestID, "retry_after", resp.Header.Get("Retry-After"))
	}
	applogger.Error("Embedding request failed", fields...)
}

func isValidEmbedding(vector []float32) bool {
	nonzero := false
	for _, component := range vector {
		if math.IsNaN(float64(component)) || math.IsInf(float64(component), 0) {
			return false
		}
		nonzero = nonzero || component != 0
	}
	return nonzero
}

// EmbedSingle returns the embedding of one text.
func (es *EmbeddingService) EmbedSingle(ctx context.Context, text string) ([]float32, error) {
	result, err := es.Embed(ctx, []string{text})
	if err != nil {
		return nil, err
	}
	return result[0], nil
}

// Probe checks one input and returns the observed dimension.
func (es *EmbeddingService) Probe(ctx context.Context) (int, error) {
	single, err := es.EmbedSingle(ctx, "Embedding connection test")
	if err != nil {
		return 0, err
	}
	return len(single), nil
}

// Dimension returns the configured actual vector dimension.
func (es *EmbeddingService) Dimension() int { return es.dim }
