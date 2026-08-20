package llm

import (
	"context"
	"fmt"

	"github.com/zendev-sh/goai"
	"github.com/zendev-sh/goai/provider"
	"github.com/zendev-sh/goai/provider/anthropic"
	"github.com/zendev-sh/goai/provider/google"
	"github.com/zendev-sh/goai/provider/ollama"
	"github.com/zendev-sh/goai/provider/openai"
)

// LLMClient defines the methods that an LLM client should implement
type LLMClient interface {
	GenerateCompletion(ctx context.Context, message string, streamToStdout bool) (string, error)
}

type GoAIClient struct {
	model        provider.LanguageModel
	systemPrompt string
	maxTokens    int
}

// NewOpenAIClient creates a new OpenAI LLM client. baseURL is optional;
// pass a non-empty value to target any OpenAI-compatible endpoint
// (e.g. Groq, DeepSeek, OpenRouter, Together, vLLM, LM Studio).
func NewOpenAIClient(apiKey, modelName, baseURL, systemPrompt string, maxTokens int) (*GoAIClient, error) {
	opts := []openai.Option{openai.WithAPIKey(apiKey)}
	if baseURL != "" {
		opts = append(opts, openai.WithBaseURL(baseURL))
	}
	model := openai.Chat(modelName, opts...)
	return &GoAIClient{
		model:        model,
		systemPrompt: systemPrompt,
		maxTokens:    maxTokens,
	}, nil
}

// NewAnthropicClient creates a new Anthropic LLM client
func NewAnthropicClient(apiKey, modelName, systemPrompt string, maxTokens int) (*GoAIClient, error) {
	model := anthropic.Chat(modelName, anthropic.WithAPIKey(apiKey))
	return &GoAIClient{
		model:        model,
		systemPrompt: systemPrompt,
		maxTokens:    maxTokens,
	}, nil
}

// NewGoogleAIClient creates a new Google AI LLM client
func NewGoogleAIClient(apiKey, modelName, systemPrompt string, maxTokens int) (*GoAIClient, error) {
	model := google.Chat(modelName, google.WithAPIKey(apiKey))
	return &GoAIClient{
		model:        model,
		systemPrompt: systemPrompt,
		maxTokens:    maxTokens,
	}, nil
}

// NewOllamaClient creates a new Ollama LLM client
func NewOllamaClient(modelName, ollamaBaseURL, systemPrompt string) (*GoAIClient, error) {
	var opts []ollama.Option
	if ollamaBaseURL != "" {
		opts = append(opts, ollama.WithBaseURL(ollamaBaseURL))
	}
	model := ollama.Chat(modelName, opts...)
	return &GoAIClient{
		model:        model,
		systemPrompt: systemPrompt,
	}, nil
}

// GenerateCompletion sends a message to the LLM and returns the response
func (c *GoAIClient) GenerateCompletion(ctx context.Context, message string, streamToStdout bool) (string, error) {
	opts := []goai.Option{
		goai.WithPrompt(message),
	}
	if c.systemPrompt != "" {
		opts = append(opts, goai.WithSystem(c.systemPrompt))
	}
	if c.maxTokens > 0 {
		opts = append(opts, goai.WithMaxOutputTokens(c.maxTokens))
	}

	if streamToStdout {
		stream, err := goai.StreamText(ctx, c.model, opts...)
		if err != nil {
			return "", fmt.Errorf("failed to stream text: %w", err)
		}
		for chunk := range stream.TextStream() {
			fmt.Print(chunk)
		}
		return "", nil
	}

	result, err := goai.GenerateText(ctx, c.model, opts...)
	if err != nil {
		return "", fmt.Errorf("failed to generate text: %w", err)
	}

	return result.Text, nil
}
