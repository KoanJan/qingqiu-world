// Package router sets up the Gin HTTP router with all API endpoints.
package api

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"qingqiu-world-server/internal/api/handler"
	"qingqiu-world-server/internal/api/middleware"
	"qingqiu-world-server/internal/config"
	"qingqiu-world-server/internal/realtime"

	"github.com/gin-gonic/gin"
)

// SetupRouter creates and configures the Gin engine with all routes.
// Includes CORS middleware, static file serving for avatars, and all API endpoints.
func SetupRouter(hub realtime.Hub) *gin.Engine {
	r := gin.Default()

	r.Use(middleware.CORS())

	h := handler.NewHandler(hub)

	r.GET("/", h.Root)
	r.GET("/api/version", h.GetVersion)
	avatarsDir := config.Get().GetAvatarsDir()
	os.MkdirAll(avatarsDir, 0755)
	r.GET("/avatars/:filename", func(c *gin.Context) {
		filename := c.Param("filename")
		if strings.Contains(filename, "..") {
			c.Status(http.StatusForbidden)
			return
		}
		filePath := filepath.Join(avatarsDir, filename)
		if _, err := os.Stat(filePath); os.IsNotExist(err) {
			c.Status(http.StatusNotFound)
			return
		}
		c.Header("Cache-Control", "public, max-age=86400")
		c.File(filePath)
	})

	api := r.Group("/api")
	{
		llmConfigs := api.Group("/llm-configs")
		{
			llmConfigs.POST("", h.CreateLLMConfig)
			llmConfigs.GET("", h.ListLLMConfigs)
			llmConfigs.GET("/:id", h.GetLLMConfig)
			llmConfigs.POST("/:id/probe", h.ProbeLLMConfig)
			llmConfigs.PUT("/:id", h.UpdateLLMConfig)
			llmConfigs.DELETE("/:id", h.DeleteLLMConfig)
		}

		ttsProviders := api.Group("/tts-providers")
		{
			ttsProviders.GET("", h.ListTTSProviders)
		}

		ttsRenderers := api.Group("/tts-renderers")
		{
			ttsRenderers.POST("", h.CreateTTSRenderer)
			ttsRenderers.GET("", h.ListTTSRenderers)
			ttsRenderers.GET("/:id", h.GetTTSRenderer)
			ttsRenderers.PUT("/:id", h.UpdateTTSRenderer)
			ttsRenderers.DELETE("/:id", h.DeleteTTSRenderer)
		}

		agentVoices := api.Group("/agent-voices")
		{
			agentVoices.GET("/agent/:id", h.GetAgentVoice)
			agentVoices.PUT("/agent/:id", h.UpsertAgentVoice)
		}

		embeddingConfigs := api.Group("/embedding-configs")
		{
			embeddingConfigs.GET("", h.ListEmbeddingConfigs)
			embeddingConfigs.GET("/status", h.GetEmbeddingStatus)
			embeddingConfigs.POST("", h.CreateEmbeddingConfig)
			embeddingConfigs.PUT("/:id", h.UpdateEmbeddingConfig)
			embeddingConfigs.PATCH("/:id", h.UpdateEmbeddingBatchSize)
			embeddingConfigs.POST("/:id/probe", h.ProbeEmbeddingConfig)
			embeddingConfigs.POST("/:id/activate", h.ActivateEmbeddingConfig)
			embeddingConfigs.DELETE("/:id", h.DeleteEmbeddingConfig)
		}
		api.POST("/embedding-switch/:id/:action", h.ControlEmbeddingSwitch)

		userProfile := api.Group("/user-profile")
		{
			userProfile.GET("", h.GetUserProfile)
			userProfile.PUT("", h.CreateOrUpdateUserProfile)
		}

		persons := api.Group("/persons")
		{
			persons.GET("/me", h.GetCurrentPerson)
		}

		agents := api.Group("/agents")
		{
			agents.POST("", middleware.RequireEmbedding, h.CreateAgent)
			agents.GET("", h.ListAgents)
			agents.GET("/with-energy", h.ListAgentsBrief)
			agents.GET("/:id", h.GetAgent)
			agents.PUT("/:id", h.UpdateAgent)
			agents.DELETE("/:id", h.DeleteAgent)
		}

		activity := api.Group("/activity")
		{
			activity.GET("/agents", h.ListActivityAgents)
			activity.GET("/agents/:id/workspaces", h.ListActivityWorkspaces)
			activity.GET("/agents/:id/workspaces/:workspace_id/works", h.ListActivityWorks)
			activity.GET("/agents/:id/works/:work_id/activities", h.GetWorkActivities)
		}

		sessions := api.Group("/sessions")
		{
			sessions.GET("", h.ListSessions)
			sessions.GET("/:id", h.GetSession)
			sessions.GET("/:id/activities", h.GetSessionActivities)
			sessions.POST("/:id/read", h.MarkSessionRead)
			sessions.PUT("/:id", h.UpdateSession)
			sessions.DELETE("/:id", h.DeleteSession)
		}

		jinshus := api.Group("/jinshus")
		{
			jinshus.POST("", h.SendJinshu)
			jinshus.GET("/sent", h.GetSentJinshus)
			jinshus.GET("/received", h.GetReceivedJinshus)
			jinshus.POST("/:id/read", h.MarkJinshuRead)
			jinshus.GET("/:id/file", h.GetJinshuFile)
		}

		messages := api.Group("/messages")
		{
			messages.GET("/:id", h.ListMessages)
			messages.GET("/:id/speech", h.GetMessageSpeech)
		}

		chat := api.Group("/chat")
		{
			chat.POST("/new", middleware.RequireEmbedding, h.CreateAndSend)
			chat.POST("/send/:session_id", middleware.RequireEmbedding, h.SendMessage)
			chat.GET("/agents/:session_id", h.GetSessionAgents)
		}
		api.GET("/notifications/stream", h.StreamNotifications)

		searchConfig := api.Group("/search-config")
		{
			searchConfig.GET("", h.GetSearchConfig)
			searchConfig.PUT("", h.UpdateSearchConfig)
		}

		uploads := api.Group("/uploads")
		{
			uploads.POST("/avatar", h.UploadAvatar)
		}

		appearance := api.Group("/appearance")
		{
			appearance.GET("/settings", h.GetSettings)
			appearance.PATCH("/settings", h.UpdateSettings)
			// User-uploaded background images (dynamic data)
			appearance.GET("/backgrounds", h.ListBackgrounds)
			appearance.GET("/backgrounds/:filename", h.ServeBackground)
			appearance.POST("/backgrounds", h.UploadBackground)
			appearance.DELETE("/backgrounds/:filename", h.DeleteBackground)
		}

		systemLLMConfig := api.Group("/system-llm-config")
		{
			systemLLMConfig.GET("", h.GetSystemLLMConfigHandler)
			systemLLMConfig.PUT("", h.UpdateSystemLLMConfigHandler)
		}

		publicExperiences := api.Group("/public-experiences")
		{
			publicExperiences.GET("", h.ListPublicExperiences)
			publicExperiences.GET("/:id", h.GetPublicExperience)
			publicExperiences.DELETE("/:id", h.DeletePublicExperience)
			publicExperiences.POST("/ingest", middleware.RequireSystemLLM, h.IngestPublicExperience)
			publicExperiences.POST("/:id/redistill", middleware.RequireSystemLLM, h.RedistillPublicExperience)
		}

		uploadedSkills := api.Group("/uploaded-skills")
		{
			uploadedSkills.GET("/:id", h.GetUploadedSkill)
		}

		kbGroup := api.Group("/kb")
		{
			kbGroup.POST("", middleware.RequireEmbedding, h.CreateKnowledgeBase)
			kbGroup.GET("", h.ListKnowledgeBases)
			kbGroup.GET("/:id", h.GetKnowledgeBase)
			kbGroup.PUT("/:id", h.UpdateKnowledgeBase)
			kbGroup.DELETE("/:id", h.DeleteKnowledgeBase)
			kbGroup.GET("/:id/documents", h.ListDocuments)
			kbGroup.POST("/:id/documents", h.UploadDocument)
			kbGroup.GET("/:id/documents/:doc_id", h.GetDocument)
			kbGroup.DELETE("/:id/documents/:doc_id", h.DeleteDocument)
			kbGroup.GET("/:id/access", h.ListKBAccess)
			kbGroup.POST("/:id/access", h.GrantKBAccess)
			kbGroup.DELETE("/:id/access/:pid", h.RevokeKBAccess)
		}
	}

	return r
}
