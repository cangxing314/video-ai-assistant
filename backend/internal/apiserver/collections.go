package apiserver

import (
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
)

func (s *server) createCollection(c *gin.Context) {
	var input struct {
		Title string `json:"title"`
	}
	if !decodeJSON(c, &input) {
		return
	}
	item, err := s.collections.Create(c.Request.Context(), c.GetString(ownerIDKey), input.Title, c.GetHeader("Idempotency-Key"))
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusCreated, item)
}

func (s *server) listCollections(c *gin.Context) {
	limit, ok := pageLimit(c)
	if !ok {
		return
	}
	items, err := s.collections.List(c.Request.Context(), c.GetString(ownerIDKey), c.Query("cursor"), limit)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, items)
}

func (s *server) getCollection(c *gin.Context) {
	id, ok := pathID(c, "collection_id")
	if !ok {
		return
	}
	item, err := s.collections.Get(c.Request.Context(), c.GetString(ownerIDKey), id)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, item)
}

func (s *server) renameCollection(c *gin.Context) {
	id, ok := pathID(c, "collection_id")
	if !ok {
		return
	}
	var input struct {
		Title    string `json:"title"`
		Revision uint64 `json:"revision"`
	}
	if !decodeJSON(c, &input) || !requireRevision(c, input.Revision) {
		return
	}
	item, err := s.collections.Rename(c.Request.Context(), c.GetString(ownerIDKey), id, input.Title, input.Revision)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, item)
}

func (s *server) listMembers(c *gin.Context) {
	id, ok := pathID(c, "collection_id")
	if !ok {
		return
	}
	limit, ok := pageLimit(c)
	if !ok {
		return
	}
	items, err := s.collections.ListMembers(c.Request.Context(), c.GetString(ownerIDKey), id, c.Query("cursor"), limit)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, items)
}

func (s *server) addMember(c *gin.Context) {
	id, ok := pathID(c, "collection_id")
	if !ok {
		return
	}
	video, ok := pathID(c, "video_id")
	if !ok {
		return
	}
	item, err := s.collections.AddMember(c.Request.Context(), c.GetString(ownerIDKey), id, video)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, item)
}

func (s *server) removeMember(c *gin.Context) {
	id, ok := pathID(c, "collection_id")
	if !ok {
		return
	}
	video, ok := pathID(c, "video_id")
	if !ok {
		return
	}
	if err := s.collections.RemoveMember(c.Request.Context(), c.GetString(ownerIDKey), id, video); err != nil {
		s.serviceError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (s *server) moveMember(c *gin.Context) {
	id, ok := pathID(c, "collection_id")
	if !ok {
		return
	}
	var input struct {
		VideoID  string          `json:"video_id"`
		Before   json.RawMessage `json:"before_video_id"`
		Revision uint64          `json:"revision"`
	}
	if !decodeJSON(c, &input) || !requireRevision(c, input.Revision) {
		return
	}
	video, ok := validateID(c, "video_id", input.VideoID)
	if !ok {
		return
	}
	var before *string
	if err := json.Unmarshal(input.Before, &before); err != nil {
		invalid(c, "before_video_id must contain a UUID or null")
		return
	}
	if before != nil {
		canonical, ok := validateID(c, "before_video_id", *before)
		if !ok {
			return
		}
		before = &canonical
	}
	item, err := s.collections.MoveMember(c.Request.Context(), c.GetString(ownerIDKey), id, video, before, input.Revision)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, item)
}

func requireRevision(c *gin.Context, revision uint64) bool {
	if revision == 0 {
		invalid(c, "revision must be a positive integer")
		return false
	}
	return true
}

func pageLimit(c *gin.Context) (int, bool) {
	value, present := c.GetQuery("limit")
	if !present {
		return 20, true
	}
	limit, err := strconv.Atoi(value)
	if err != nil || limit < 1 || limit > 100 {
		invalid(c, "limit must be between 1 and 100")
		return 0, false
	}
	return limit, true
}
