package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	apiresponse "qingqiu-world-server/internal/api/response"
	"qingqiu-world-server/internal/database"
	"qingqiu-world-server/internal/model"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func TestEmbeddingProbeFailuresReturnSavedDraftInBusinessResponse(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "embedding.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err = db.AutoMigrate(&model.EmbeddingConfig{}); err != nil {
		t.Fatal(err)
	}
	previous := database.DB
	database.DB = db
	t.Cleanup(func() {
		database.DB = previous
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	const original = "{\n  \"error\": {\"message\": \"provider does not support dimensions\"}\n}\n"
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Model string `json:"model"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if input.Model == "reject" {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(original))
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[1,0]}]}`))
	}))
	defer provider.Close()
	h := &Handler{}
	router := gin.New()
	router.POST("/embedding-configs", h.CreateEmbeddingConfig)
	router.PUT("/embedding-configs/:id", h.UpdateEmbeddingConfig)
	router.POST("/embedding-configs/:id/probe", h.ProbeEmbeddingConfig)

	requestConfig := func(method, path, body string) embeddingConfigResponse {
		t.Helper()
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK || !strings.HasPrefix(recorder.Header().Get("Content-Type"), "application/json") {
			t.Fatalf("%s returned a non-business response: %d %s", path, recorder.Code, recorder.Body.String())
		}
		if recorder.Header().Get("X-Embedding-Config-ID") != "" {
			t.Fatal("draft ID must be in the response data")
		}
		var envelope struct {
			Code *int                    `json:"code"`
			Data embeddingConfigResponse `json:"data"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
			t.Fatal(err)
		}
		if envelope.Code == nil || *envelope.Code != apiresponse.CodeSuccess || envelope.Data.ID <= 0 {
			t.Fatalf("%s did not return a saved configuration: %s", path, recorder.Body.String())
		}
		return envelope.Data
	}
	fields := func(modelID string, dim int) string {
		t.Helper()
		data, err := json.Marshal(map[string]any{
			"name": "Test configuration", "base_url": provider.URL, "model_id": modelID, "requested_dimensions": dim,
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}

	draft := requestConfig(http.MethodPost, "/embedding-configs", fields("reject", 3))
	draftPath := "/embedding-configs/" + strconv.FormatInt(draft.ID, 10)
	retested := requestConfig(http.MethodPost, draftPath+"/probe", "")
	for _, failed := range []embeddingConfigResponse{draft, retested} {
		if failed.ID != draft.ID || failed.ProbeStatus != model.EmbeddingProbeFailed || failed.ProbeError == nil ||
			failed.ProbeError.ProviderStatus != http.StatusUnprocessableEntity || failed.ProbeError.ProviderBody != original {
			t.Fatalf("probe failure did not preserve the draft and provider diagnostic: %+v", failed.ProbeError)
		}
	}

	var saved model.EmbeddingConfig
	if err = db.First(&saved, draft.ID).Error; err != nil || saved.ProbeStatus != model.EmbeddingProbeFailed ||
		saved.EmbeddingDimension != 0 || string(saved.ProbeError.Body) != original {
		t.Fatalf("failed probe did not preserve draft: %+v, %v", saved, err)
	}

	mismatch := requestConfig(http.MethodPut, draftPath, fields("test", 3))
	if mismatch.ID != draft.ID || mismatch.ProbeStatus != model.EmbeddingProbeFailed || mismatch.ProbeError == nil ||
		mismatch.ProbeError.ProviderStatus != 0 || mismatch.ProbeError.ProviderBody != "" ||
		!strings.Contains(mismatch.ProbeError.Message, "has dimension 2, expected 3") {
		t.Fatalf("response validation did not return a local probe diagnostic: %+v", mismatch.ProbeError)
	}
	corrected := requestConfig(http.MethodPut, draftPath, fields("test", 2))
	if corrected.ID != draft.ID || corrected.ProbeStatus != model.EmbeddingProbePassed ||
		corrected.EmbeddingDimension != 2 || corrected.ProbeError != nil {
		t.Fatalf("correcting the draft did not verify the original configuration: %+v", corrected)
	}
	var count int64
	if err := db.Model(&model.EmbeddingConfig{}).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("expected one configuration after correction, got %d: %v", count, err)
	}

	if err := db.Exec(`CREATE TRIGGER reject_probe_result BEFORE UPDATE ON embedding_configs
		WHEN NEW.model_id = 'storage-fault' AND NEW.probe_status = 2
		BEGIN SELECT RAISE(ABORT, 'probe write failed'); END`).Error; err != nil {
		t.Fatal(err)
	}
	incomplete := requestConfig(http.MethodPost, "/embedding-configs", fields("storage-fault", 2))
	if incomplete.ProbeStatus != model.EmbeddingUnprobed || incomplete.ProbeError == nil ||
		incomplete.ProbeError.Message != "Embedding probe did not complete" {
		t.Fatalf("incomplete automatic probe hid the committed draft: %+v", incomplete.ProbeError)
	}
	var unprobed model.EmbeddingConfig
	if err := db.First(&unprobed, incomplete.ID).Error; err != nil || unprobed.ProbeStatus != model.EmbeddingUnprobed {
		t.Fatalf("probe write failure changed the saved result: %v, status %d", err, unprobed.ProbeStatus)
	}
}

func TestEmbeddingSaveRequiresConfigurationName(t *testing.T) {
	h := &Handler{}
	router := gin.New()
	router.POST("/embedding-configs", h.CreateEmbeddingConfig)
	router.PUT("/embedding-configs/:id", h.UpdateEmbeddingConfig)
	for _, route := range []struct{ method, path string }{
		{http.MethodPost, "/embedding-configs"},
		{http.MethodPut, "/embedding-configs/1"},
	} {
		for _, field := range []string{"", `,"name":""`, `,"name":"\t\u3000"`} {
			body := `{"base_url":"https://example.test","model_id":"test"` + field + `}`
			request := httptest.NewRequest(route.method, route.path, strings.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			var envelope apiresponse.Response
			if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
				t.Fatal(err)
			}
			if response.Code != http.StatusOK || envelope.Code != apiresponse.CodeBadRequest || !strings.Contains(envelope.Message, "configuration name is required") {
				t.Fatalf("%s should reject a missing or blank name: status %d, body %q", route.method, response.Code, response.Body.String())
			}
		}
	}
}
