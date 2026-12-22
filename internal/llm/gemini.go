package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/DannyahIA/argus/internal/review"
)

// DefaultGeminiModel is used when --model is not given with --provider gemini.
const DefaultGeminiModel = "gemini-2.0-flash"

// GeminiAPIKey returns the API key from GEMINI_API_KEY, or "" if unset.
func GeminiAPIKey() string {
	return strings.TrimSpace(os.Getenv("GEMINI_API_KEY"))
}

// geminiBaseURL returns the API base URL. GEMINI_API_BASE_URL exists
// only so tests can point the client at a local stub server; in normal
// use it is always the real Google endpoint.
func geminiBaseURL() string {
	if u := strings.TrimSpace(os.Getenv("GEMINI_API_BASE_URL")); u != "" {
		return strings.TrimSuffix(u, "/")
	}
	return "https://generativelanguage.googleapis.com/v1beta"
}

// Gemini is a Provider backed by the Google Gemini API.
type Gemini struct {
	Model  string
	APIKey string
	Client *http.Client
}

// NewGemini builds a Gemini provider. It returns an error when
// GEMINI_API_KEY is not set, with instructions on how to get one.
func NewGemini(model string) (*Gemini, error) {
	key := GeminiAPIKey()
	if key == "" {
		return nil, fmt.Errorf("GEMINI_API_KEY is not set — get a key at https://aistudio.google.com/apikey and export GEMINI_API_KEY=<key>")
	}
	return &Gemini{
		Model:  model,
		APIKey: key,
		Client: &http.Client{
			Timeout: 180 * time.Second,
		},
	}, nil
}

// Name implements Provider.
func (g *Gemini) Name() string {
	return fmt.Sprintf("gemini (%s)", g.Model)
}

type geminiRequest struct {
	Contents []geminiContent `json:"contents"`
}

type geminiContent struct {
	Parts []geminiPart `json:"parts"`
}

type geminiPart struct {
	Text string `json:"text"`
}

type geminiResponse struct {
	Candidates []struct {
		Content struct {
			Parts []geminiPart `json:"parts"`
		} `json:"content"`
	} `json:"candidates"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// Review implements Provider.
func (g *Gemini) Review(ctx context.Context, req ReviewRequest) ([]review.Finding, error) {
	text, err := g.Complete(ctx, BuildPrompt(req))
	if err != nil {
		return nil, err
	}
	return ParseFindings(text)
}

// Complete runs one prompt -> text round trip, the transport the
// v4 Narrator is built over.
func (g *Gemini) Complete(ctx context.Context, prompt string) (string, error) {
	body, err := json.Marshal(geminiRequest{
		Contents: []geminiContent{{Parts: []geminiPart{{Text: prompt}}}},
	})
	if err != nil {
		return "", err
	}

	endpoint := fmt.Sprintf("%s/models/%s:generateContent",
		geminiBaseURL(), url.PathEscape(g.Model))
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	// Never in the URL: transport errors echo the full URL into reports.
	httpReq.Header.Set("x-goog-api-key", g.APIKey)

	resp, err := g.Client.Do(httpReq)
	if err != nil {
		return "", fmt.Errorf("could not reach the Gemini API: %w", err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	var parsed geminiResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", fmt.Errorf("could not parse Gemini response: %w", err)
	}
	if parsed.Error != nil {
		return "", fmt.Errorf("Gemini API error: %s", parsed.Error.Message)
	}
	if len(parsed.Candidates) == 0 || len(parsed.Candidates[0].Content.Parts) == 0 {
		return "", fmt.Errorf("Gemini returned no content")
	}
	return parsed.Candidates[0].Content.Parts[0].Text, nil
}
