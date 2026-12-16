package web

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/agent"
)

func agentJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		slog.Error("write assistant response", "error", err)
	}
}

func agentError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, agent.ErrNotFound), errors.Is(err, agent.ErrAttachmentNotFound):
		http.Error(w, "not found", http.StatusNotFound)
	case errors.Is(err, agent.ErrInvalidInput), errors.Is(err, agent.ErrInvalidConfirm), errors.Is(err, agent.ErrAttachmentType):
		http.Error(w, "invalid input", http.StatusBadRequest)
	case errors.Is(err, agent.ErrAttachmentTooLarge):
		http.Error(w, "attachment too large", http.StatusRequestEntityTooLarge)
	case errors.Is(err, agent.ErrTurnBusy):
		http.Error(w, "Another assistant turn is already running in this conversation.", http.StatusConflict)
	default:
		slog.Error("assistant API", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
}

func agentDecode(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return false
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return false
	}
	return true
}

func (s *Server) handleAgentConversations(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFromContext(r.Context())
	items, err := s.agentStore.ListConversations(r.Context(), sess.UserID)
	if err != nil {
		agentError(w, err)
		return
	}
	if items == nil {
		items = []agent.Conversation{}
	}
	agentJSON(w, http.StatusOK, map[string]any{"conversations": items})
}

func (s *Server) handleAgentCreateConversation(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Title string `json:"title"`
	}
	if !agentDecode(w, r, &input) {
		return
	}
	if strings.TrimSpace(input.Title) == "" {
		http.Error(w, "title is required", http.StatusBadRequest)
		return
	}
	sess, _ := sessionFromContext(r.Context())
	conversation, err := s.agentStore.CreateConversation(r.Context(), sess.UserID, input.Title)
	if err != nil {
		agentError(w, err)
		return
	}
	agentJSON(w, http.StatusCreated, conversation)
}

func (s *Server) handleAgentConversation(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFromContext(r.Context())
	id := r.PathValue("id")
	conversation, err := s.agentStore.GetConversation(r.Context(), sess.UserID, id)
	if err != nil {
		agentError(w, err)
		return
	}
	messages, err := s.agentStore.ListMessages(r.Context(), sess.UserID, id)
	if err != nil {
		agentError(w, err)
		return
	}
	if messages == nil {
		messages = []agent.Message{}
	}
	pending, err := s.agentStore.IssuePendingConfirmationTokens(r.Context(), sess.UserID, id)
	if err != nil {
		agentError(w, err)
		return
	}
	turns := agent.BuildTranscriptTurns(messages, pending, func(content string) string {
		return string(RenderChatMarkdown(content))
	})
	agentJSON(w, http.StatusOK, map[string]any{"conversation": conversation, "turns": turns,
		"messages": messages, "pending_confirmations": pending})
}

func (s *Server) handleAgentRenameConversation(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Title string `json:"title"`
	}
	if !agentDecode(w, r, &input) {
		return
	}
	sess, _ := sessionFromContext(r.Context())
	id := r.PathValue("id")
	if err := s.agentStore.RenameConversation(r.Context(), sess.UserID, id, input.Title); err != nil {
		agentError(w, err)
		return
	}
	agentJSON(w, http.StatusOK, map[string]any{"id": id, "title": strings.TrimSpace(input.Title), "title_manual": true})
}

func (s *Server) handleAgentDeleteConversation(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFromContext(r.Context())
	if err := s.agentStore.DeleteConversation(r.Context(), sess.UserID, r.PathValue("id")); err != nil {
		agentError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAgentAttachments(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFromContext(r.Context())
	items, err := s.agentAttachments.ListLibrary(r.Context(), sess.UserID)
	if err != nil {
		agentError(w, err)
		return
	}
	if items == nil {
		items = []agent.Attachment{}
	}
	agentJSON(w, http.StatusOK, map[string]any{"attachments": items})
}

func (s *Server) handleAgentUpload(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(maxMultipartMemory); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			http.Error(w, "attachment too large", http.StatusRequestEntityTooLarge)
		} else {
			http.Error(w, "invalid multipart upload", http.StatusBadRequest)
		}
		return
	}
	defer func() { _ = r.MultipartForm.RemoveAll() }()
	sess, _ := sessionFromContext(r.Context())
	conversationID := r.FormValue("conversation_id")
	if conversationID != "" {
		if _, err := s.agentStore.GetConversation(r.Context(), sess.UserID, conversationID); err != nil {
			agentError(w, err)
			return
		}
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		http.Error(w, "file required", http.StatusBadRequest)
		return
	}
	defer func() { _ = file.Close() }()
	item, err := s.agentAttachments.Save(r.Context(), sess.UserID, conversationID, nil, file, header.Filename)
	if err != nil {
		agentError(w, err)
		return
	}
	agentJSON(w, http.StatusCreated, item)
}

func (s *Server) handleAgentAttachment(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFromContext(r.Context())
	item, file, err := s.agentAttachments.OpenAttachment(r.Context(), sess.UserID, r.PathValue("id"))
	if err != nil {
		agentError(w, err)
		return
	}
	defer func() { _ = file.Close() }()
	disposition := "attachment"
	if item.MIME == "application/pdf" || strings.HasPrefix(item.MIME, "image/") {
		disposition = "inline"
	}
	w.Header().Set("Content-Type", item.MIME)
	w.Header().Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": item.Filename}))
	w.Header().Set("Cache-Control", "private, no-store")
	http.ServeContent(w, r, item.Filename, time.Time{}, file)
}

func (s *Server) handleAgentDeleteAttachment(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFromContext(r.Context())
	if err := s.agentAttachments.DeleteFromLibrary(r.Context(), sess.UserID, r.PathValue("id")); err != nil {
		agentError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
