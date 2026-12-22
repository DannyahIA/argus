package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/DannyahIA/argus/internal/review"
)

// DefaultOllamaModel is the code model used when --model is not given.
// It is a good balance of quality and size for a local laptop run.
const DefaultOllamaModel = "qwen2.5-coder:7b"

// OllamaHost returns the Ollama base URL, honoring OLLAMA_HOST.
func OllamaHost() string {
	if h := strings.TrimSpace(os.Getenv("OLLAMA_HOST")); h != "" {
		return strings.TrimSuffix(h, "/")
	}
	return "http://localhost:11434"
}

// Ollama is a Provider backed by a local Ollama server.
type Ollama struct {
	Host   string
	Model  string
	Client *http.Client
}

// NewOllama builds an Ollama provider with a sane HTTP timeout.
func NewOllama(model string) *Ollama {
	return &Ollama{
		Host:  OllamaHost(),
		Model: model,
		Client: &http.Client{
			Timeout: 180 * time.Second,
		},
	}
}

// Name implements Provider.
func (o *Ollama) Name() string {
	return fmt.Sprintf("ollama (%s)", o.Model)
}

type ollamaRequest struct {
	Model   string        `json:"model"`
	Prompt  string        `json:"prompt"`
	Stream  bool          `json:"stream"`
	Options ollamaOptions `json:"options"`
}

type ollamaOptions struct {
	NumCtx int `json:"num_ctx"`
}

type ollamaResponse struct {
	Response string `json:"response"`
	Error    string `json:"error"`
}

// contextWindow sizes num_ctx for the prompt. Without it Ollama uses
// its own default (4k on small GPUs) and silently truncates. The
// estimate is pessimistic (3 bytes per token) and leaves room for
// the answer, rounded up to a multiple of 4096 with an 8k floor.
// OLLAMA_NUM_CTX overrides it, for machines short on memory.
func contextWindow(prompt string) int {
	if n, err := strconv.Atoi(os.Getenv("OLLAMA_NUM_CTX")); err == nil && n > 0 {
		return n
	}
	const step, floor, answer = 4096, 8192, 2048
	need := len(prompt)/3 + answer
	return max(floor, (need+step-1)/step*step)
}

// Review implements Provider.
func (o *Ollama) Review(ctx context.Context, req ReviewRequest) ([]review.Finding, error) {
	text, err := o.Complete(ctx, BuildPrompt(req))
	if err != nil {
		return nil, err
	}
	return ParseFindings(text)
}

// Complete runs one prompt -> text round trip. It is the transport
// the v4 Narrator is built over: Argus finds, the model narrates.
func (o *Ollama) Complete(ctx context.Context, prompt string) (string, error) {
	body, err := json.Marshal(ollamaRequest{
		Model:   o.Model,
		Prompt:  prompt,
		Stream:  false,
		Options: ollamaOptions{NumCtx: contextWindow(prompt)},
	})
	if err != nil {
		return "", err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, o.Host+"/api/generate", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := o.Client.Do(httpReq)
	if err != nil {
		return "", fmt.Errorf("Ollama is not reachable at %s — start it with `ollama serve` and pull a model with `ollama pull %s` (underlying error: %w)", o.Host, o.Model, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		if strings.Contains(string(raw), "model") && strings.Contains(string(raw), "not found") {
			return "", fmt.Errorf("Ollama does not have model %q — pull it with `ollama pull %s`", o.Model, o.Model)
		}
		return "", fmt.Errorf("Ollama returned HTTP %d: %s", resp.StatusCode, truncate(string(raw), 300))
	}

	var parsed ollamaResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", fmt.Errorf("could not parse Ollama response: %w", err)
	}
	if parsed.Error != "" {
		return "", fmt.Errorf("Ollama error: %s", parsed.Error)
	}
	return parsed.Response, nil
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}
