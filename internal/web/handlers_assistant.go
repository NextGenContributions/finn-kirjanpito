package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/nextgencontributions/finn-kirjanpito/internal/agent"
	"github.com/nextgencontributions/finn-kirjanpito/internal/i18n"
)

type assistantPageView struct {
	baseView
	Conversations []agent.Conversation
	Conversation  *agent.Conversation
	Messages      []agent.Message
	Pending       []agent.PendingConfirmation
	Attachments   []agent.Attachment
}

func assistantAttachments(parts []json.RawMessage) []struct{ ID, Filename string } {
	var result []struct{ ID, Filename string }
	for _, raw := range parts {
		var part struct {
			ID       string `json:"attachment_id"`
			Filename string `json:"filename"`
		}
		if json.Unmarshal(raw, &part) == nil && part.ID != "" && part.Filename != "" {
			result = append(result, struct{ ID, Filename string }{part.ID, part.Filename})
		}
	}
	return result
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
	view := assistantPageView{
		baseView:      s.newBaseView(r, "assistant.title", "assistant"),
		Conversations: conversations,
		Conversation:  conversation,
		Messages:      messages,
		Pending:       pending,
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
	sess, _ := sessionFromContext(r.Context())
	conversation, err := s.agentStore.CreateConversation(r.Context(), sess.UserID, "")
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
	Message       string             `json:"message"`
	Content       string             `json:"content"`
	PageContext   *agent.PageContext `json:"page_context"`
	AttachmentIDs []string           `json:"attachment_ids"`
}

func (s *Server) handleAssistantMessage(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFromContext(r.Context())
	id := r.PathValue("id")
	if _, err := s.agentStore.GetConversation(r.Context(), sess.UserID, id); err != nil {
		agentError(w, err)
		return
	}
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
	a := *s.assistant
	a.Tools.Lang = i18n.DetectLang(r)
	ctx, cancel := contextWithRequest(r)
	defer cancel()
	streamAssistantEvents(w, cancel, func(emit func(agent.Event)) error {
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
	agentJSON(w, http.StatusOK, map[string]bool{"cancelled": true})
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
	a := *s.assistant
	a.Tools.Lang = i18n.DetectLang(r)
	ctx, cancel := contextWithRequest(r)
	defer cancel()
	streamAssistantEvents(w, cancel, func(emit func(agent.Event)) error {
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

func streamAssistantEvents(w http.ResponseWriter, cancel context.CancelFunc, run func(func(agent.Event)) error) {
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
	hadErrorEvent := false
	emit := func(event agent.Event) {
		mu.Lock()
		defer mu.Unlock()
		if writeErr != nil {
			return
		}
		if event.Type == "error" {
			hadErrorEvent = true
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
	if writeErr != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return
	}
	if err != nil && !hadErrorEvent {
		emit(agent.Event{Type: "error", Code: "provider_error", Message: err.Error()})
	}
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

var markdownToken = regexp.MustCompile(`\*\*[^*\n]+\*\*|` + "`[^`\n]+`" + `|\*[^*\n]+\*|\[[^\]\n]+\]\([^) \n]+\)`)

func assistantMarkdown(source string) template.HTML {
	var out strings.Builder
	last := 0
	for _, match := range markdownToken.FindAllStringIndex(source, -1) {
		out.WriteString(html.EscapeString(source[last:match[0]]))
		token := source[match[0]:match[1]]
		switch {
		case strings.HasPrefix(token, "**"):
			out.WriteString("<strong>" + html.EscapeString(token[2:len(token)-2]) + "</strong>")
		case strings.HasPrefix(token, "`"):
			out.WriteString("<code>" + html.EscapeString(token[1:len(token)-1]) + "</code>")
		case strings.HasPrefix(token, "*"):
			out.WriteString("<em>" + html.EscapeString(token[1:len(token)-1]) + "</em>")
		default:
			parts := strings.SplitN(token[1:len(token)-1], "](", 2)
			if len(parts) != 2 || !safeAssistantLink(parts[1]) {
				out.WriteString(html.EscapeString(token))
			} else {
				out.WriteString(`<a href="` + html.EscapeString(parts[1]) + `">` + html.EscapeString(parts[0]) + "</a>")
			}
		}
		last = match[1]
	}
	out.WriteString(html.EscapeString(source[last:]))
	return template.HTML(strings.ReplaceAll(out.String(), "\n", "<br>"))
}

func safeAssistantLink(raw string) bool {
	if strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "//") {
		return true
	}
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil
}
