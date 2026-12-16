package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/agent"
	"github.com/nextgencontributions/finn-kirjanpito/internal/agent/llm"
	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
)

type assistantPageView struct {
	baseView
	Conversations []agent.Conversation
	Conversation  *agent.Conversation
	TurnsJSON     string
	Attachments   []agent.Attachment
}

func (s *Server) renderAssistantPage(w http.ResponseWriter, r *http.Request, conversation *agent.Conversation, messages []agent.Message) {
	sess, _ := sessionFromContext(r.Context())
	conversations, err := s.agentStore.ListConversations(r.Context(), sess.UserID)
	if err != nil {
		agentError(w, err)
		return
	}
	attachments, err := s.agentAttachments.ListLibrary(r.Context(), sess.UserID)
	if err != nil {
		agentError(w, err)
		return
	}
	var pending []agent.PendingConfirmation
	if conversation != nil {
		pending, err = s.agentStore.IssuePendingConfirmationTokens(r.Context(), sess.UserID, conversation.ID)
		if err != nil {
			agentError(w, err)
			return
		}
	}
	turns := agent.BuildTranscriptTurns(messages, pending, func(content string) string {
		return string(RenderChatMarkdown(content))
	})
	turnsJSON, err := json.Marshal(turns)
	if err != nil {
		agentError(w, err)
		return
	}
	view := assistantPageView{
		baseView:      s.newBaseView(r, "assistant.title", "assistant"),
		Conversations: conversations,
		Conversation:  conversation,
		TurnsJSON:     string(turnsJSON),
		Attachments:   attachments,
	}
	w.Header().Set("Cache-Control", "no-store")
	s.render(w, r, http.StatusOK, "assistant.html", view)
}

func (s *Server) handleAssistantIndex(w http.ResponseWriter, r *http.Request) {
	if id := r.URL.Query().Get("c"); id != "" {
		sess, _ := sessionFromContext(r.Context())
		if _, err := s.agentStore.GetConversation(r.Context(), sess.UserID, id); err != nil {
			agentError(w, err)
			return
		}
		http.Redirect(w, r, "/assistant/"+url.PathEscape(id), http.StatusSeeOther)
		return
	}
	s.renderAssistantPage(w, r, nil, nil)
}

func (s *Server) handleAssistantConversationPage(w http.ResponseWriter, r *http.Request) {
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
	s.renderAssistantPage(w, r, &conversation, messages)
}

func (s *Server) handleAssistantCreate(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	title := strings.TrimSpace(r.FormValue("title"))
	if title == "" {
		http.Redirect(w, r, "/assistant", http.StatusSeeOther)
		return
	}
	sess, _ := sessionFromContext(r.Context())
	conversation, err := s.agentStore.CreateConversation(r.Context(), sess.UserID, title)
	if err != nil {
		agentError(w, err)
		return
	}
	http.Redirect(w, r, "/assistant/"+url.PathEscape(conversation.ID), http.StatusSeeOther)
}

func (s *Server) handleAssistantRename(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	sess, _ := sessionFromContext(r.Context())
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	id := r.PathValue("id")
	if err := s.agentStore.RenameConversation(r.Context(), sess.UserID, id, r.FormValue("title")); err != nil {
		agentError(w, err)
		return
	}
	http.Redirect(w, r, "/assistant/"+url.PathEscape(id), http.StatusSeeOther)
}

func (s *Server) handleAssistantDelete(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFromContext(r.Context())
	if err := s.agentStore.DeleteConversation(r.Context(), sess.UserID, r.PathValue("id")); err != nil {
		agentError(w, err)
		return
	}
	http.Redirect(w, r, "/assistant", http.StatusSeeOther)
}

type assistantMessageInput struct {
	ConversationID          string             `json:"conversation_id"`
	Message                 string             `json:"message"`
	Content                 string             `json:"content"`
	PageContext             *agent.PageContext `json:"page_context"`
	AttachmentIDs           []string           `json:"attachment_ids"`
	RetryUserMessageID      int64              `json:"retry_user_message_id"`
	RetryAssistantMessageID int64              `json:"retry_assistant_message_id"`
}

func (s *Server) handleAssistantMessage(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFromContext(r.Context())
	id := r.PathValue("id")
	var input assistantMessageInput
	if !decodeAssistantJSON(w, r, &input, 64<<10) {
		return
	}
	if input.Message == "" {
		input.Message = input.Content
	}
	if strings.TrimSpace(input.Message) == "" || len(input.Message) > 32<<10 {
		http.Error(w, "message is required and must be at most 32 KiB", http.StatusBadRequest)
		return
	}
	if !s.assistantLimiter.allow(sess.UserID, time.Now()) {
		w.Header().Set("Retry-After", "300")
		agentJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate_limit", "message": "Too many assistant messages"})
		return
	}
	if id == "" {
		id = input.ConversationID
	}
	retry := input.RetryUserMessageID != 0 || input.RetryAssistantMessageID != 0
	if retry && (id == "" || input.RetryUserMessageID <= 0 || input.RetryAssistantMessageID <= 0) {
		agentError(w, agent.ErrInvalidInput)
		return
	}
	var created *agent.Conversation
	var firstMessageID int64
	var claim string
	if id == "" {
		title := agent.FallbackTitle(input.Message)
		if title == "" {
			title = i18n.T(i18n.DetectLang(r), "assistant.new_conversation")
		}
		conversation, message, token, err := s.agentStore.CreateConversationWithClaim(r.Context(), sess.UserID,
			title, agent.Message{Role: "user", Content: input.Message}, input.AttachmentIDs)
		if err != nil {
			agentError(w, err)
			return
		}
		id = conversation.ID
		firstMessageID = message.ID
		created = &conversation
		claim = token
	} else if _, err := s.agentStore.GetConversation(r.Context(), sess.UserID, id); err != nil {
		agentError(w, err)
		return
	}
	if claim == "" {
		var err error
		claim, err = s.agentStore.ClaimTurn(r.Context(), sess.UserID, id)
		if err != nil {
			agentError(w, err)
			return
		}
	}
	defer func() {
		if err := s.agentStore.ReleaseTurn(context.Background(), id, claim); err != nil {
			slog.Error("release assistant turn", "error", err)
		}
	}()
	if retry {
		if err := s.agentStore.DeleteErroredAssistantTurn(r.Context(), sess.UserID, id, input.RetryAssistantMessageID, input.RetryUserMessageID); err != nil {
			agentError(w, err)
			return
		}
	}
	a := *s.assistant
	a.Tools.Lang = i18n.DetectLang(r)
	ctx, cancel := contextWithRequest(r)
	defer cancel()
	streamAssistantEvents(w, r, cancel, func(emit func(agent.Event)) error {
		if created != nil {
			emit(agent.Event{Type: "conversation_created", ConversationID: id, Title: created.Title,
				CreatedAt: created.CreatedAt, UpdatedAt: created.UpdatedAt})
			return a.RunPersistedTurn(ctx, sess.UserID, id, firstMessageID, input.PageContext, emit)
		}
		if retry {
			return a.RunPersistedTurn(ctx, sess.UserID, id, input.RetryUserMessageID, input.PageContext, emit)
		}
		return a.TurnWithAttachments(ctx, sess.UserID, id, input.Message, input.PageContext, input.AttachmentIDs, emit)
	})
}

func (s *Server) handleAssistantCancelConfirm(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFromContext(r.Context())
	id := r.PathValue("id")
	if _, err := s.agentStore.GetConversation(r.Context(), sess.UserID, id); err != nil {
		agentError(w, err)
		return
	}
	var input struct {
		Token string `json:"token"`
	}
	if !decodeAssistantJSON(w, r, &input, 16<<10) {
		return
	}
	if err := s.agentStore.CancelConfirmation(r.Context(), sess.UserID, id, input.Token); err != nil {
		agentError(w, err)
		return
	}
	messages, err := s.agentStore.ListMessages(r.Context(), sess.UserID, id)
	if err != nil {
		agentError(w, err)
		return
	}
	turns := agent.BuildTranscriptTurns(messages, nil, func(content string) string {
		return string(RenderChatMarkdown(content))
	})
	var turn *agent.TranscriptTurn
	for i := len(turns) - 1; i >= 0; i-- {
		if turns[i].Role == "assistant" {
			turn = &turns[i]
			break
		}
	}
	agentJSON(w, http.StatusOK, map[string]any{"cancelled": true, "turn": turn})
}

func (s *Server) handleAssistantConfirm(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFromContext(r.Context())
	id := r.PathValue("id")
	if _, err := s.agentStore.GetConversation(r.Context(), sess.UserID, id); err != nil {
		agentError(w, err)
		return
	}
	var input struct {
		Token string `json:"token"`
	}
	if !decodeAssistantJSON(w, r, &input, 16<<10) {
		return
	}
	if input.Token == "" {
		http.Error(w, "confirmation token is required", http.StatusBadRequest)
		return
	}
	claim, err := s.agentStore.ClaimTurn(r.Context(), sess.UserID, id)
	if err != nil {
		agentError(w, err)
		return
	}
	defer func() {
		if err := s.agentStore.ReleaseTurn(context.Background(), id, claim); err != nil {
			slog.Error("release assistant turn", "error", err)
		}
	}()
	a := *s.assistant
	a.Tools.Lang = i18n.DetectLang(r)
	ctx, cancel := contextWithRequest(r)
	defer cancel()
	streamAssistantEvents(w, r, cancel, func(emit func(agent.Event)) error {
		return a.ConfirmForUser(ctx, sess.UserID, id, input.Token, emit)
	})
}

func contextWithRequest(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithCancel(r.Context())
}

func decodeAssistantJSON(w http.ResponseWriter, r *http.Request, dst any, maxBytes int64) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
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

func streamAssistantEvents(w http.ResponseWriter, r *http.Request, cancel context.CancelFunc, run func(func(agent.Event)) error) {
	controller := http.NewResponseController(w)
	if err := controller.SetWriteDeadline(time.Time{}); err != nil && !errors.Is(err, http.ErrNotSupported) {
		slog.Error("clear assistant stream deadline", "error", err)
		http.Error(w, "stream unavailable", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache, no-store, no-transform")
	h.Set("X-Accel-Buffering", "no")
	h.Set("Connection", "keep-alive")
	var mu sync.Mutex
	started := false
	writeErr := error(nil)
	terminalSent := false
	doneSent := false
	emit := func(event agent.Event) {
		mu.Lock()
		defer mu.Unlock()
		if writeErr != nil {
			return
		}
		switch event.Type {
		case "turn_error", "turn_aborted", "message_done":
			terminalSent = true
		case "done":
			terminalSent, doneSent = true, true
		}
		if event.Type == "message_done" && event.ContentHTML == "" && event.Content != "" {
			event.ContentHTML = string(RenderChatMarkdown(event.Content))
		}
		if (event.Type == "turn_error" || event.Type == "turn_aborted") && event.PartialHTML == "" && event.Content != "" {
			event.PartialHTML = string(RenderChatMarkdown(event.Content))
		}
		if event.Turn != nil && event.Turn.Content != "" {
			event.Turn.ContentHTML = string(RenderChatMarkdown(event.Turn.Content))
		}
		started = true
		data, err := json.Marshal(event)
		if err == nil {
			_, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event.Type, data)
		}
		if err == nil {
			err = controller.Flush()
		}
		if err != nil {
			writeErr = err
			cancel()
		}
	}
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				mu.Lock()
				if writeErr == nil {
					started = true
					_, writeErr = fmt.Fprint(w, ": ping\n\n")
					if writeErr == nil {
						writeErr = controller.Flush()
					}
					if writeErr != nil {
						cancel()
					}
				}
				mu.Unlock()
			}
		}
	}()
	err := run(emit)
	close(done)
	<-stopped
	if errors.Is(err, agent.ErrInvalidConfirm) && !started {
		w.Header().Del("Content-Type")
		agentError(w, err)
		return
	}
	if writeErr != nil {
		return
	}
	if err != nil && !terminalSent {
		if r.Context().Err() != nil || errors.Is(err, context.Canceled) {
			emit(agent.Event{Type: "turn_aborted", Content: ""})
		} else {
			code, message, retryable := streamError(err)
			emit(agent.Event{Type: "turn_error", Code: code, Message: message, Retryable: retryable})
		}
	}
	if !doneSent {
		reason := "error"
		if r.Context().Err() != nil || errors.Is(err, context.Canceled) {
			reason = "aborted"
		} else if err == nil {
			reason = "stop"
		}
		emit(agent.Event{Type: "done", StoppedReason: reason})
	}
}

func streamError(err error) (code, message string, retryable bool) {
	code, message, retryable = "provider_error", "The assistant could not complete this turn. Please try again.", true
	var provider *llm.ProviderError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout", "The assistant turn timed out. Please try again.", true
	case errors.As(err, &provider):
		return provider.Code, provider.Message, provider.Code != "disabled"
	case errors.Is(err, agent.ErrAssistantDisabled):
		return "disabled", "The assistant is disabled.", false
	}
	return
}

func (s *Server) handleAssistantConversationUpload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 11<<20)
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
	id := r.PathValue("id")
	if _, err := s.agentStore.GetConversation(r.Context(), sess.UserID, id); err != nil {
		agentError(w, err)
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		http.Error(w, "file required", http.StatusBadRequest)
		return
	}
	defer func() { _ = file.Close() }()
	item, err := s.agentAttachments.Save(r.Context(), sess.UserID, id, nil, file, header.Filename)
	if err != nil {
		agentError(w, err)
		return
	}
	agentJSON(w, http.StatusCreated, item)
}

func (s *Server) handleAssistantLibrary(w http.ResponseWriter, r *http.Request) {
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

func (s *Server) handleAssistantLibraryFile(w http.ResponseWriter, r *http.Request) {
	s.handleAgentAttachment(w, r)
}

func (s *Server) handleAssistantLibraryDelete(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFromContext(r.Context())
	if err := s.agentAttachments.DeleteFromLibrary(r.Context(), sess.UserID, r.PathValue("id")); err != nil {
		agentError(w, err)
		return
	}
	if r.Method == http.MethodDelete {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, "/assistant", http.StatusSeeOther)
}
