package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/rs/zerolog/log"
)

const (
	defaultLLMProvider        = "openai"
	defaultOpenAIModel        = "gpt-5-nano"
	defaultOpenAIMaxTokens    = 1024
	defaultOllamaModel        = "llama3.2:1b"
	defaultOllamaBaseURL      = "http://localhost:11434"
	defaultAnthropicModel     = "claude-haiku-4-5-20251001"
	defaultAnthropicMaxTokens = 1024
	defaultGoogleAIModel      = "gemini-2.5-flash-lite"
	defaultGoogleAIMaxTokens  = 1024
)

const defaultSystemPrompt = `
Generate an edgy, short sentence in modern Gen-Z tone about the given emoji name,
and attempt to use a modern and humorous pop culture reference. Do not use proper
punctuation, especially periods. Make sure to wrap the exact emoji name as-provided
in colons so it can be properly formatted into a Slack emoji. For example, if the
emoji name is "smile", the included string should be ":smile:". Don't use other emojis.
`

// APIProvider is the shared shape of the API-key-based LLM providers.
// BaseURL is honored only by providers whose SDK accepts an override
// (openai today); leave it empty to use the provider default.
type APIProvider struct {
	APIKey    string
	Model     string
	MaxTokens int
	BaseURL   string
}

type Config struct {
	Slack struct {
		BotToken string
		AppToken string
		Channel  string
		LogOnly  bool
	}
	OpenAI    APIProvider
	Anthropic APIProvider
	GoogleAI  APIProvider
	Ollama    struct {
		Model   string
		BaseURL string
	}
	LLMProvider  string
	SystemPrompt string
	SQLitePath   string
	// HealthAddr is the listen address for the /healthz and /readyz HTTP
	// endpoints (e.g. ":8080"). Empty disables the health server.
	HealthAddr string
}

func New() *Config {
	c := &Config{}

	c.Slack.BotToken = os.Getenv("SLACK_BOT_TOKEN")
	c.Slack.AppToken = os.Getenv("SLACK_APP_TOKEN")
	c.Slack.Channel = os.Getenv("SLACK_CHANNEL")
	c.Slack.LogOnly = envBool("SLACK_LOG_ONLY", false)
	if c.Slack.LogOnly {
		log.Info().Msg("SLACK_LOG_ONLY enabled: messages will be logged but not sent to Slack")
	}

	c.SQLitePath = os.Getenv("SQLITE_PATH")
	c.HealthAddr = os.Getenv("HEALTH_ADDR")

	c.LLMProvider = envString("LLM_PROVIDER", defaultLLMProvider)
	c.SystemPrompt = strings.TrimSpace(envString("LLM_SYSTEM_PROMPT", defaultSystemPrompt))

	switch c.LLMProvider {
	case "openai":
		c.OpenAI = loadAPIProvider("OPENAI", defaultOpenAIModel, defaultOpenAIMaxTokens)
	case "anthropic":
		c.Anthropic = loadAPIProvider("ANTHROPIC", defaultAnthropicModel, defaultAnthropicMaxTokens)
	case "googleai":
		c.GoogleAI = loadAPIProvider("GOOGLEAI", defaultGoogleAIModel, defaultGoogleAIMaxTokens)
	case "ollama":
		c.Ollama.Model = envString("OLLAMA_MODEL", defaultOllamaModel)
		c.Ollama.BaseURL = envString("OLLAMA_BASE_URL", defaultOllamaBaseURL)
		log.Info().Str("provider", "ollama").Str("model", c.Ollama.Model).Str("baseURL", c.Ollama.BaseURL).Msg("configured")
	}
	// Unknown providers fall through unchanged; Validate() surfaces them
	// as an error rather than silently rewriting to the default.

	return c
}

func loadAPIProvider(prefix, defaultModel string, defaultMax int) APIProvider {
	p := APIProvider{
		APIKey:    os.Getenv(prefix + "_API_KEY"),
		Model:     envString(prefix+"_MODEL", defaultModel),
		MaxTokens: envInt(prefix+"_MAX_TOKENS", defaultMax),
		BaseURL:   os.Getenv(prefix + "_BASE_URL"),
	}
	ev := log.Info().Str("provider", strings.ToLower(prefix)).Str("model", p.Model)
	if p.BaseURL != "" {
		ev = ev.Str("baseURL", p.BaseURL)
	}
	ev.Msg("configured")
	return p
}

func envString(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	log.Debug().Str(key, def).Msg("environment variable not set, using default")
	return def
}

func envInt(key string, def int) int {
	raw := os.Getenv(key)
	if raw == "" {
		log.Debug().Int(key, def).Msg("environment variable not set, using default")
		return def
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		log.Warn().Err(err).Str(key, raw).Int("default", def).Msg("failed to parse environment variable; using default")
		return def
	}
	return v
}

func envBool(key string, def bool) bool {
	raw := os.Getenv(key)
	if raw == "" {
		return def
	}
	v, err := strconv.ParseBool(raw)
	if err != nil {
		log.Warn().Err(err).Str(key, raw).Bool("default", def).Msg("failed to parse environment variable; using default")
		return def
	}
	return v
}

func (c *Config) Validate() error {
	if c.Slack.BotToken == "" {
		return errors.New("SLACK_BOT_TOKEN is not set")
	}
	if c.Slack.AppToken == "" {
		return errors.New("SLACK_APP_TOKEN is not set")
	}
	if c.Slack.Channel == "" {
		return errors.New("SLACK_CHANNEL is not set")
	}

	switch c.LLMProvider {
	case "openai":
		return requireAPIKey("OPENAI", c.OpenAI.APIKey)
	case "anthropic":
		return requireAPIKey("ANTHROPIC", c.Anthropic.APIKey)
	case "googleai":
		return requireAPIKey("GOOGLEAI", c.GoogleAI.APIKey)
	case "ollama":
		if c.Ollama.Model == "" {
			return errors.New("OLLAMA_MODEL is not set")
		}
		if c.Ollama.BaseURL == "" {
			return errors.New("OLLAMA_BASE_URL is not set")
		}
		return nil
	}
	return fmt.Errorf("unsupported LLM_PROVIDER: %s", c.LLMProvider)
}

func requireAPIKey(prefix, value string) error {
	if value == "" {
		return fmt.Errorf("%s_API_KEY is not set", prefix)
	}
	return nil
}
