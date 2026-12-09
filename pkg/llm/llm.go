package llm

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/zendev-sh/goai"
	goaiprovider "github.com/zendev-sh/goai/provider"
	"github.com/zendev-sh/goai/provider/anthropic"
	"github.com/zendev-sh/goai/provider/google"
	"github.com/zendev-sh/goai/provider/ollama"
	"github.com/zendev-sh/goai/provider/openai"
)

// LLMClient defines the methods that an LLM client should implement
type LLMClient interface {
	GenerateCompletion(ctx context.Context, message string) (string, error)
}

// Config is the settings for one provider. Grouped into a struct rather
// than passed positionally because APIKey, Model and BaseURL are all
// strings and transposing two of them would compile cleanly.
type Config struct {
	// APIKey authenticates to a hosted provider. Unused by ollama, which
	// runs locally and has no key.
	APIKey string
	Model  string
	// BaseURL overrides the provider endpoint. Honored by openai (to
	// target any OpenAI-compatible provider: Groq, DeepSeek, OpenRouter,
	// Together, vLLM, LM Studio) and by ollama. Ignored by anthropic and
	// google, whose SDKs accept no override.
	BaseURL      string
	SystemPrompt string
	// MaxTokens caps the response length. Zero leaves the provider
	// default in place.
	MaxTokens int
}

type GoAIClient struct {
	model        goaiprovider.LanguageModel
	systemPrompt string
	maxTokens    int
}

// New builds a client for the named provider ("openai", "anthropic",
// "googleai" or "ollama"), returning an error for anything else. Callers
// used to pick from four near-identical constructors behind their own
// switch; the provider name is data, so the switch belongs here.
func New(name string, cfg Config) (*GoAIClient, error) {
	model, err := languageModel(name, cfg)
	if err != nil {
		return nil, err
	}
	return &GoAIClient{
		model:        model,
		systemPrompt: cfg.SystemPrompt,
		maxTokens:    cfg.MaxTokens,
	}, nil
}

func languageModel(name string, cfg Config) (goaiprovider.LanguageModel, error) {
	switch name {
	case "openai":
		opts := []openai.Option{openai.WithAPIKey(cfg.APIKey)}
		if cfg.BaseURL != "" {
			opts = append(opts, openai.WithBaseURL(cfg.BaseURL))
		}
		return openai.Chat(cfg.Model, opts...), nil
	case "anthropic":
		return anthropic.Chat(cfg.Model, anthropic.WithAPIKey(cfg.APIKey)), nil
	case "googleai":
		return google.Chat(cfg.Model, google.WithAPIKey(cfg.APIKey)), nil
	case "ollama":
		var opts []ollama.Option
		if cfg.BaseURL != "" {
			opts = append(opts, ollama.WithBaseURL(cfg.BaseURL))
		}
		return ollama.Chat(cfg.Model, opts...), nil
	}
	return nil, fmt.Errorf("unsupported LLM provider: %s", name)
}

// GenerateCompletion sends a message to the LLM and returns the response
func (c *GoAIClient) GenerateCompletion(ctx context.Context, message string) (string, error) {
	opts := []goai.Option{
		goai.WithPrompt(message),
	}
	if c.systemPrompt != "" {
		opts = append(opts, goai.WithSystem(c.systemPrompt))
	}
	if c.maxTokens > 0 {
		opts = append(opts, goai.WithMaxOutputTokens(c.maxTokens))
	}

	result, err := goai.GenerateText(ctx, c.model, opts...)
	if err != nil {
		return "", fmt.Errorf("failed to generate text: %w", err)
	}

	if strings.TrimSpace(result.Text) == "" {
		return "", errors.New("LLM returned empty text")
	}
	return result.Text, nil
}
