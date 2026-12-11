package handler

import (
	"errors"
	"fmt"
	"strconv"

	"qingqiu-world-server/internal/api/response"
	"qingqiu-world-server/internal/database"
	applogger "qingqiu-world-server/internal/logger"
	"qingqiu-world-server/internal/model"
	"qingqiu-world-server/internal/service/embedding"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func embeddingError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		response.NotFound(c, "Embedding configuration not found")
	case errors.Is(err, embedding.ErrConflict), errors.Is(err, embedding.ErrInvalidConfig):
		response.BadRequest(c, err.Error())
	default:
		applogger.Error("Embedding settings request failed", "error", err)
		response.InternalError(c, "Embedding operation failed")
	}
}

type embeddingConfigResponse struct {
	model.EmbeddingConfig
	ProbeError *embeddingProbeErrorResponse `json:"probe_error,omitempty"`
}

type embeddingProbeErrorResponse struct {
	ProviderStatus int    `json:"provider_status,omitempty"`
	ProviderBody   string `json:"provider_body,omitempty"`
	Message        string `json:"message,omitempty"`
}

func configResponse(config model.EmbeddingConfig) embeddingConfigResponse {
	result := embeddingConfigResponse{EmbeddingConfig: config}
	issue := config.ProbeError
	if issue.Status != 0 || issue.Message != "" {
		result.ProbeError = &embeddingProbeErrorResponse{
			ProviderStatus: issue.Status,
			ProviderBody:   string(issue.Body),
			Message:        issue.Message,
		}
	}
	return result
}

func (h *Handler) ListEmbeddingConfigs(c *gin.Context) {
	var configs []model.EmbeddingConfig
	if err := database.DB.WithContext(c.Request.Context()).Where("deleted = ?", false).Order("id").Find(&configs).Error; err != nil {
		embeddingError(c, err)
		return
	}
	rows := make([]embeddingConfigResponse, 0, len(configs))
	for _, config := range configs {
		rows = append(rows, configResponse(config))
	}
	response.Success(c, rows)
}

func (h *Handler) GetEmbeddingStatus(c *gin.Context) {
	status, err := embedding.GetStatus(c.Request.Context())
	if err != nil {
		embeddingError(c, err)
		return
	}
	response.Success(c, status)
}

func saveEmbeddingConfig(c *gin.Context, id int64) {
	var req embedding.ConfigFields
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, err.Error())
		return
	}
	config, err := embedding.SaveConfiguration(c.Request.Context(), id, req)
	if err != nil {
		embeddingError(c, err)
		return
	}
	response.Success(c, configResponse(config))
}

func embeddingID(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		embeddingError(c, embedding.InvalidID())
		return 0, false
	}
	return id, true
}

func (h *Handler) CreateEmbeddingConfig(c *gin.Context) { saveEmbeddingConfig(c, 0) }
func (h *Handler) UpdateEmbeddingConfig(c *gin.Context) {
	if id, ok := embeddingID(c); ok {
		saveEmbeddingConfig(c, id)
	}
}
func (h *Handler) UpdateEmbeddingBatchSize(c *gin.Context) {
	id, ok := embeddingID(c)
	if !ok {
		return
	}
	var req struct {
		BatchSize int `json:"batch_size"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, err.Error())
		return
	}
	config, err := embedding.UpdateBatchSize(c.Request.Context(), id, req.BatchSize)
	if err != nil {
		embeddingError(c, err)
		return
	}
	response.Success(c, configResponse(config))
}
func (h *Handler) ProbeEmbeddingConfig(c *gin.Context) {
	if id, ok := embeddingID(c); ok {
		config, err := embedding.ProbeConfiguration(c.Request.Context(), id)
		if err != nil {
			embeddingError(c, err)
			return
		}
		response.Success(c, configResponse(config))
	}
}
func (h *Handler) DeleteEmbeddingConfig(c *gin.Context) {
	if id, ok := embeddingID(c); ok {
		if err := embedding.DeleteConfiguration(c.Request.Context(), id); err != nil {
			embeddingError(c, err)
			return
		}
		response.Success(c, nil)
	}
}
func (h *Handler) ActivateEmbeddingConfig(c *gin.Context) {
	if id, ok := embeddingID(c); ok {
		task, err := embedding.Activate(c.Request.Context(), id)
		if err != nil {
			embeddingError(c, err)
			return
		}
		response.Success(c, task)
	}
}
func (h *Handler) ControlEmbeddingSwitch(c *gin.Context) {
	if id, ok := embeddingID(c); ok {
		var err error
		switch c.Param("action") {
		case "cancel":
			err = embedding.Cancel(c.Request.Context(), id)
		case "retry":
			err = embedding.Retry(c.Request.Context(), id)
		default:
			err = fmt.Errorf("%w: unknown task action", embedding.ErrInvalidConfig)
		}
		if err != nil {
			embeddingError(c, err)
			return
		}
		response.Success(c, nil)
	}
}
