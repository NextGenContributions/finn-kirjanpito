// Package docproc extracts invoice fields from uploaded documents using the
// assistant's configured LLM provider. It is optional: the deterministic local
// text-layer reader remains the fallback, and nothing is posted automatically.
package docproc

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/nextgencontributions/finn-kirjanpito/internal/agent/llm"
	settingscrypto "github.com/nextgencontributions/finn-kirjanpito/internal/crypto"
	"github.com/nextgencontributions/finn-kirjanpito/internal/files"
)

// ErrDisabled means the option is off or the provider is not configured.
var ErrDisabled = errors.New("document processing is not configured")

const maxDocumentBytes = 20 << 20

// Processor reads documents with the provider saved in agent_settings.
type Processor struct {
	DB      *sql.DB
	DataDir string
	HTTP    *http.Client
}

type providerConfig struct {
	Provider   string
	BaseURL    string
	APIStyle   string
	Model      string
	APIKey     string
	Enabled    bool
	Configured bool
}

func (p Processor) config(ctx context.Context) (providerConfig, error) {
	var cfg providerConfig
	var encrypted string
	var documentProcessing int
	if p.DB == nil {
		return cfg, ErrDisabled
	}
	err := p.DB.QueryRowContext(ctx, `SELECT enabled, provider_preset, base_url, api_style, model,
		llm_api_key_enc, document_processing FROM agent_settings WHERE id = 1`).
		Scan(&cfg.Enabled, &cfg.Provider, &cfg.BaseURL, &cfg.APIStyle, &cfg.Model, &encrypted, &documentProcessing)
	if err != nil {
		return cfg, fmt.Errorf("load document processing settings: %w", err)
	}
	if documentProcessing != 1 || strings.TrimSpace(cfg.Model) == "" || strings.TrimSpace(cfg.BaseURL) == "" {
		return cfg, ErrDisabled
	}
	cfg.Configured = true
	if encrypted != "" {
		cfg.APIKey, err = (settingscrypto.SecretBox{DataDir: p.DataDir}).Decrypt(encrypted)
		if err != nil {
			return cfg, fmt.Errorf("decrypt document processing key: %w", err)
		}
	}
	return cfg, nil
}

// Available reports whether document processing is enabled and configured.
func (p Processor) Available(ctx context.Context) bool {
	_, err := p.config(ctx)
	return err == nil
}

// Fields is the provider's proposal; keys match the purchase import fields.
type Fields map[string]string

const extractionPrompt = `You read one supplier invoice (osto-lasku) for a Finnish company. ` +
	`Return ONLY a JSON object (no markdown, no prose) with exactly these string keys: ` +
	`supplier_name, business_id, invoice_number, invoice_date, due_date, currency, ` +
	`net_total, vat_total, gross_total, vat_rate, iban, reference. ` +
	`Dates must be YYYY-MM-DD. Amounts must be decimal strings with a dot, e.g. "1234.56". ` +
	`vat_rate is the VAT percentage as a number string, e.g. "25.5". ` +
	`Use an empty string for any value you cannot read. Never invent values. ` +
	`If the document is not an invoice, return all empty strings.`

// Propose asks the configured provider for invoice fields. text is the local
// text-layer result; when it has no usable text the PDF bytes are attached for
// multimodal providers.
func (p Processor) Propose(ctx context.Context, filename string, data []byte, text files.PDFText) (Fields, error) {
	cfg, err := p.config(ctx)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 || len(data) > maxDocumentBytes {
		return nil, errors.New("document is empty or too large for document processing")
	}
	hasText := text.Status == files.PDFTextOK && strings.TrimSpace(text.Text()) != ""
	req, err := request(cfg.APIStyle, filename, data, text.Text(), hasText)
	if err != nil {
		return nil, err
	}
	req.Model = cfg.Model
	req.MaxTokens = 2048
	client := &llm.Client{Provider: cfg.Provider, BaseURL: cfg.BaseURL, APIStyle: cfg.APIStyle,
		APIKey: cfg.APIKey, HTTP: p.HTTP}
	var out strings.Builder
	err = client.StreamChat(ctx, req, func(event llm.Event) error {
		if event.Err != nil {
			return event.Err
		}
		if event.Type == "text_delta" {
			out.WriteString(event.Text)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return parseFields(out.String())
}

func request(style, filename string, data []byte, text string, hasText bool) (llm.Request, error) {
	dataURL := "data:application/pdf;base64," + base64.StdEncoding.EncodeToString(data)
	if style == llm.Responses {
		content := []map[string]any{{"type": "input_text", "text": extractionPrompt}}
		if hasText {
			content = append(content, map[string]any{"type": "input_text", "text": "Invoice text:\n" + text})
		} else {
			content = append(content, map[string]any{"type": "input_file", "filename": filename, "file_data": dataURL})
		}
		input, err := json.Marshal([]any{map[string]any{"role": "user", "content": content}})
		if err != nil {
			return llm.Request{}, err
		}
		return llm.Request{Input: input, HasMedia: true}, nil
	}
	var userContent any
	if hasText {
		userContent = "Invoice text:\n" + text
	} else {
		userContent = []any{
			map[string]any{"type": "text", "text": extractionPrompt},
			map[string]any{"type": "file", "file": map[string]string{"filename": filename, "file_data": dataURL}},
		}
	}
	messages, err := json.Marshal([]any{
		map[string]any{"role": "system", "content": extractionPrompt},
		map[string]any{"role": "user", "content": userContent},
	})
	if err != nil {
		return llm.Request{}, err
	}
	return llm.Request{Messages: messages, HasMedia: !hasText}, nil
}

func parseFields(raw string) (Fields, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errors.New("the provider returned no text")
	}
	start := strings.IndexByte(raw, '{')
	end := strings.LastIndexByte(raw, '}')
	if start < 0 || end <= start {
		return nil, errors.New("the provider did not return a JSON object")
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(raw[start:end+1]), &decoded); err != nil {
		return nil, fmt.Errorf("decode provider response: %w", err)
	}
	out := Fields{}
	for key, value := range decoded {
		out[key] = scalarString(value)
	}
	return out, nil
}

func scalarString(value any) string {
	switch v := value.(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(v)
	case nil:
		return ""
	default:
		return strings.TrimSpace(fmt.Sprint(v))
	}
}

// ReadAllLimited is a helper for callers that already stream the document.
func ReadAllLimited(r io.Reader) ([]byte, error) {
	return io.ReadAll(io.LimitReader(r, maxDocumentBytes+1))
}
