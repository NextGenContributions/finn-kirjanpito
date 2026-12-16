package agent

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nextgencontributions/finn-kirjanpito/internal/agent/llm"
)

// FallbackTitle derives the immediate title from the first user message.
func FallbackTitle(message string) string {
	message = strings.NewReplacer("\n", " ", "\r", " ", "`", "", "#", "", "*", "", "[", "", "]", "", "(", "", ")", "").Replace(message)
	message = strings.Join(strings.Fields(message), " ")
	runes := []rune(message)
	if len(runes) <= 48 {
		return message
	}
	cut := 47
	for cut > 0 && !unicode.IsSpace(runes[cut]) {
		cut--
	}
	if cut == 0 {
		cut = 47
	}
	return strings.TrimSpace(string(runes[:cut])) + "…"
}

func sanitizeTitle(raw string) string {
	line := ""
	for _, candidate := range strings.Split(raw, "\n") {
		if strings.TrimSpace(candidate) != "" {
			line = strings.TrimSpace(candidate)
			break
		}
	}
	for _, prefix := range []string{"Title:", "Otsikko:"} {
		if strings.HasPrefix(strings.ToLower(line), strings.ToLower(prefix)) {
			line = strings.TrimSpace(line[len(prefix):])
		}
	}
	line = strings.Trim(line, "\"'`«»#*- ")
	line = strings.Join(strings.Fields(line), " ")
	line = strings.TrimRight(line, ".:")
	runes := []rune(line)
	if len(runes) > 60 {
		line = string(runes[:60])
	}
	return strings.TrimSpace(line)
}

func (a *Agent) generateAutoTitle(ctx context.Context, userMessage, assistantText string) (string, error) {
	settings, err := a.Settings.Load(ctx)
	if err != nil {
		return "", err
	}
	if !settings.Enabled {
		return "", ErrAssistantDisabled
	}
	userPrompt := "User: " + truncateRunes(userMessage, 300) + "\nAssistant: " + truncateRunes(assistantText, 300)
	messages := []Message{{Role: "user", Content: userPrompt}}
	request, err := buildRequest(settings.APIStyle,
		"Generate a concise 3 to 6 word title for this bookkeeping conversation in the same language as the user's message. Output ONLY the plain title text: no quotes, no prefix, no markdown, no trailing period.",
		"", messages, nil)
	if err != nil {
		return "", err
	}
	request.MaxTokens = 24
	var response strings.Builder
	err = a.Settings.StreamChat(ctx, request, a.Referer, a.HTTP, func(event llm.Event) error {
		if event.Type == "text_delta" {
			response.WriteString(event.Text)
		}
		return ctx.Err()
	})
	if err != nil {
		return "", err
	}
	title := sanitizeTitle(response.String())
	if title == "" || !utf8.ValidString(title) {
		return "", ErrEmptyAutoTitle
	}
	return title, nil
}

func (a *Agent) autoTitle(ctx context.Context, userID int64, conversationID, userMessage, assistantText string) (string, bool) {
	var manual, generated bool
	err := a.Store.DB.QueryRowContext(ctx, `SELECT title_manual, title_auto_generated
		FROM agent_conversations WHERE id = ? AND user_id = ?`, conversationID, userID).Scan(&manual, &generated)
	if err != nil || manual || generated {
		return "", false
	}
	title := FallbackTitle(userMessage)
	if title == "" {
		title = "New conversation"
	}
	generationCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 6*time.Second)
	defer cancel()
	generatedTitle, generationErr := a.generateAutoTitle(generationCtx, userMessage, assistantText)
	if generationErr == nil {
		title = generatedTitle
	} else {
		slog.Debug("assistant auto-title generation failed", "error", generationErr)
	}
	applied, err := a.Store.SetAutoTitle(generationCtx, userID, conversationID, title)
	if err != nil {
		slog.Debug("assistant auto-title persistence failed", "error", err)
		return "", false
	}
	return title, applied
}

func (a *Agent) firstUserMessage(ctx context.Context, conversationID string) (string, error) {
	var content string
	err := a.Store.DB.QueryRowContext(ctx, `SELECT content FROM agent_messages
		WHERE conversation_id = ? AND role = 'user' AND is_internal = 0 ORDER BY id LIMIT 1`,
		conversationID).Scan(&content)
	if err != nil {
		return "", err
	}
	return content, nil
}

var (
	ErrAssistantDisabled = errors.New("assistant is disabled")
	ErrEmptyAutoTitle    = errors.New("LLM returned an empty title")
)
