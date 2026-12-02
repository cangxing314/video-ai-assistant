package apiserver

import (
	"bytes"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"videoassistant/backend/internal/evaluation"
)

func (s *server) registerEvaluation(api *gin.RouterGroup) {
	if s.evaluation == nil {
		return
	}
	group := api.Group("/eval", s.requireAuth, func(c *gin.Context) { c.Header("Cache-Control", "no-store") })
	group.GET("/profile", s.evaluationProfile)
	group.POST("/datasets/import", s.importEvaluationDataset)
	group.GET("/datasets", s.listEvaluationDatasets)
	group.POST("/experiments", s.createEvaluation)
	group.GET("/experiments", s.listEvaluations)
	group.GET("/experiments/:experiment_id", s.getEvaluation)
	group.POST("/experiments/:experiment_id/cancel", s.cancelEvaluation)
	group.PUT("/experiments/:experiment_id/results/:result_id/review", s.reviewEvaluation)
	group.GET("/experiments/:experiment_id/export", s.exportEvaluation)
	group.GET("/compare", s.compareEvaluations)
}

func (s *server) evaluationProfile(c *gin.Context) {
	profile, enabled := s.evaluation.Capabilities()
	c.JSON(http.StatusOK, gin.H{"enabled": enabled, "runtime": profile})
}

func (s *server) importEvaluationDataset(c *gin.Context) {
	var input evaluation.DatasetInput
	if decodeJSONLimit(c, &input, 8<<20) {
		result, err := s.evaluation.Import(c.Request.Context(), c.GetString(ownerIDKey), c.GetHeader("Idempotency-Key"), input)
		s.noteResponse(c, http.StatusCreated, result, err)
	}
}

func (s *server) listEvaluationDatasets(c *gin.Context) {
	if before, limit, ok := historyPage(c); ok {
		result, err := s.evaluation.ListDatasets(c.Request.Context(), c.GetString(ownerIDKey), before, limit)
		s.noteResponse(c, http.StatusOK, result, err)
	}
}

func (s *server) createEvaluation(c *gin.Context) {
	var input evaluation.ExperimentInput
	if decodeJSON(c, &input) {
		result, err := s.evaluation.Create(c.Request.Context(), c.GetString(ownerIDKey), c.GetHeader("Idempotency-Key"), input)
		s.noteResponse(c, http.StatusAccepted, result, err)
	}
}

func (s *server) listEvaluations(c *gin.Context) {
	if before, limit, ok := historyPage(c); ok {
		result, err := s.evaluation.ListExperiments(c.Request.Context(), c.GetString(ownerIDKey), before, limit)
		s.noteResponse(c, http.StatusOK, result, err)
	}
}

func (s *server) getEvaluation(c *gin.Context) {
	if id, ok := pathID(c, "experiment_id"); ok {
		result, err := s.evaluation.Report(c.Request.Context(), c.GetString(ownerIDKey), id)
		s.noteResponse(c, http.StatusOK, result, err)
	}
}

func (s *server) cancelEvaluation(c *gin.Context) {
	if id, ok := pathID(c, "experiment_id"); ok {
		result, err := s.evaluation.Cancel(c.Request.Context(), c.GetString(ownerIDKey), id)
		s.noteResponse(c, http.StatusAccepted, result, err)
	}
}

func (s *server) reviewEvaluation(c *gin.Context) {
	experiment, ok := pathID(c, "experiment_id")
	if !ok {
		return
	}
	result, ok := pathID(c, "result_id")
	var input evaluation.HumanScore
	if !ok || !decodeJSON(c, &input) {
		return
	}
	if err := s.evaluation.Review(c.Request.Context(), c.GetString(ownerIDKey), experiment, result, input); err != nil {
		s.serviceError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (s *server) exportEvaluation(c *gin.Context) {
	id, ok := pathID(c, "experiment_id")
	if !ok {
		return
	}
	report, err := s.evaluation.Report(c.Request.Context(), c.GetString(ownerIDKey), id)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	var data bytes.Buffer
	if err := evaluation.WriteCSV(&data, report); err != nil {
		s.serviceError(c, err)
		return
	}
	c.Header("Content-Disposition", "attachment; filename=experiment-"+id+".csv")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Data(http.StatusOK, "text/csv; charset=utf-8", data.Bytes())
}

func (s *server) compareEvaluations(c *gin.Context) {
	ids := strings.Split(c.Query("experiment_ids"), ",")
	if len(ids) < 2 || len(ids) > 4 {
		invalid(c, "choose 2 to 4 experiments")
		return
	}
	for i, id := range ids {
		normalized, ok := validateID(c, "experiment_ids", id)
		if !ok {
			return
		}
		ids[i] = normalized
	}
	result, err := s.evaluation.Compare(c.Request.Context(), c.GetString(ownerIDKey), ids)
	s.noteResponse(c, http.StatusOK, result, err)
}
