package apiserver

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"videoassistant/backend/internal/notes"
)

func (s *server) registerNotes(api *gin.RouterGroup) {
	if s.notes == nil {
		return
	}
	group := api.Group("/notes/:note_id", s.requireAuth, func(c *gin.Context) { c.Header("Cache-Control", "no-store") })
	group.GET("", s.getNote)
	group.PATCH("", s.saveNote)
	group.POST("/proposals", s.createNoteProposal)
	group.GET("/proposals/:proposal_id", s.getNoteProposal)
	group.POST("/proposals/:proposal_id/apply", s.applyNoteProposal)
	group.PUT("/answers/:run_id", s.attachNoteAnswer)
	if s.ingest != nil {
		group.GET("/export", s.exportNote)
		group.GET("/evidence/:kind/:evidence_id", s.getNoteEvidence)
		group.GET("/frames/:frame_id/image", s.noteFrameImage)
	}
}

func (s *server) getNote(c *gin.Context) {
	id, ok := pathID(c, "note_id")
	if ok {
		note, err := s.notes.Get(c.Request.Context(), c.GetString(ownerIDKey), id)
		s.noteResponse(c, http.StatusOK, note, err)
	}
}

func (s *server) saveNote(c *gin.Context) {
	id, ok := pathID(c, "note_id")
	var input notes.Update
	if ok && decodeJSONLimit(c, &input, 3<<20) {
		note, err := s.notes.Save(c.Request.Context(), c.GetString(ownerIDKey), id, input)
		s.noteResponse(c, http.StatusOK, note, err)
	}
}

func (s *server) createNoteProposal(c *gin.Context) {
	id, ok := pathID(c, "note_id")
	var input notes.ProposalInput
	if !ok || !decodeJSON(c, &input) {
		return
	}
	if input.ChapterID, ok = validateID(c, "chapter_id", input.ChapterID); !ok {
		return
	}
	proposal, err := s.notes.CreateProposal(c.Request.Context(), c.GetString(ownerIDKey), id, c.GetHeader("Idempotency-Key"), input)
	s.noteResponse(c, http.StatusCreated, proposal, err)
}

func (s *server) getNoteProposal(c *gin.Context) {
	id, ok := pathID(c, "note_id")
	if !ok {
		return
	}
	if proposalID, ok := pathID(c, "proposal_id"); ok {
		proposal, err := s.notes.GetProposal(c.Request.Context(), c.GetString(ownerIDKey), id, proposalID)
		s.noteResponse(c, http.StatusOK, proposal, err)
	}
}

func (s *server) applyNoteProposal(c *gin.Context) {
	id, ok := pathID(c, "note_id")
	if !ok {
		return
	}
	var input struct {
		Revision uint64 `json:"revision"`
	}
	if proposal, ok := pathID(c, "proposal_id"); ok && decodeJSON(c, &input) {
		note, err := s.notes.ApplyProposal(c.Request.Context(), c.GetString(ownerIDKey), id, proposal, input.Revision)
		s.noteResponse(c, http.StatusOK, note, err)
	}
}

func (s *server) attachNoteAnswer(c *gin.Context) {
	id, ok := pathID(c, "note_id")
	if !ok {
		return
	}
	var input struct {
		Revision uint64 `json:"revision"`
	}
	if run, ok := pathID(c, "run_id"); ok && decodeJSON(c, &input) {
		note, err := s.notes.AttachAnswer(c.Request.Context(), c.GetString(ownerIDKey), id, run, input.Revision)
		s.noteResponse(c, http.StatusOK, note, err)
	}
}

func (s *server) noteResponse(c *gin.Context, status int, response any, err error) {
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(status, response)
}

func (s *server) getNoteEvidence(c *gin.Context) {
	note, ok := pathID(c, "note_id")
	if !ok {
		return
	}
	if id, ok := pathID(c, "evidence_id"); ok {
		evidence, err := s.ingest.GetNoteEvidence(c.Request.Context(), c.GetString(ownerIDKey), note, c.Param("kind"), id)
		s.noteResponse(c, http.StatusOK, evidence, err)
	}
}

func (s *server) noteFrameImage(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	note, ok := pathID(c, "note_id")
	if !ok {
		return
	}
	if frame, ok := pathID(c, "frame_id"); ok {
		file, digest, err := s.ingest.OpenNoteFrame(c.Request.Context(), c.GetString(ownerIDKey), note, frame)
		s.serveFrameImage(c, file, digest, err)
	}
}
