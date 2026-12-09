package config

import (
	"errors"
	"fmt"
	"net/url"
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

// providerDefaults describes every supported LLM provider. The map key
// is the LLM_PROVIDER value and also the environment variable prefix, so
// "anthropic" reads ANTHROPIC_API_KEY, ANTHROPIC_MODEL and so on.
//
// needsAPIKey is what separates a hosted provider from a local one:
// Ollama runs on your own machine and has no key to supply.
var providerDefaults = map[string]struct {
	model       string
	maxTokens   int
	baseURL     string
	needsAPIKey bool
}{
	"openai":    {model: defaultOpenAIModel, maxTokens: defaultOpenAIMaxTokens, needsAPIKey: true},
	"anthropic": {model: defaultAnthropicModel, maxTokens: defaultAnthropicMaxTokens, needsAPIKey: true},
	"googleai":  {model: defaultGoogleAIModel, maxTokens: defaultGoogleAIMaxTokens, needsAPIKey: true},
	"ollama":    {model: defaultOllamaModel, baseURL: defaultOllamaBaseURL},
}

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
	// Provider holds the settings for the selected LLMProvider only.
	// Exactly one provider is ever configured per process, so there is
	// no reason to carry three empty ones alongside it.
	Provider     APIProvider
	LLMProvider  string
	SystemPrompt string
	SQLitePath   string
	// HealthAddr is the listen address for the /healthz and /readyz HTTP
	// endpoints (e.g. ":8080"). Empty disables the health server.
	HealthAddr string
	// MetricsEnabled controls whether /metrics is served on HealthAddr.
	// Only meaningful when HealthAddr is set, since the metrics endpoint
	// shares that listener.
	MetricsEnabled bool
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
	c.MetricsEnabled = envBool("METRICS_ENABLED", true)

	c.LLMProvider = envString("LLM_PROVIDER", defaultLLMProvider)
	c.SystemPrompt = strings.TrimSpace(envString("LLM_SYSTEM_PROMPT", defaultSystemPrompt))

	// Unknown providers are left unconfigured; Validate() surfaces them
	// as an error rather than silently rewriting to the default.
	if def, ok := providerDefaults[c.LLMProvider]; ok {
		c.Provider = loadAPIProvider(c.LLMProvider, def.model, def.maxTokens, def.baseURL)
	}

	return c
}

// loadAPIProvider reads one provider's settings. The provider name
// doubles as the environment variable prefix: "openai" -> OPENAI_*.
func loadAPIProvider(provider, defaultModel string, defaultMax int, defaultBaseURL string) APIProvider {
	prefix := strings.ToUpper(provider)
	p := APIProvider{
		APIKey:    os.Getenv(prefix + "_API_KEY"),
		Model:     envString(prefix+"_MODEL", defaultModel),
		BaseURL:   envString(prefix+"_BASE_URL", defaultBaseURL),
		MaxTokens: defaultMax,
	}
	if defaultMax > 0 {
		p.MaxTokens = envInt(prefix+"_MAX_TOKENS", defaultMax)
	}
	ev := log.Info().Str("provider", provider).Str("model", p.Model)
	if p.BaseURL != "" {
		// Redacted() masks any user:password embedded in the URL.
		redacted := p.BaseURL
		if u, err := url.Parse(p.BaseURL); err == nil {
			redacted = u.Redacted()
		}
		ev = ev.Str("baseURL", redacted)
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

	def, ok := providerDefaults[c.LLMProvider]
	if !ok {
		return fmt.Errorf("unsupported LLM_PROVIDER: %s", c.LLMProvider)
	}
	prefix := strings.ToUpper(c.LLMProvider)
	if def.needsAPIKey && c.Provider.APIKey == "" {
		return fmt.Errorf("%s_API_KEY is not set", prefix)
	}
	if c.Provider.Model == "" {
		return fmt.Errorf("%s_MODEL is not set", prefix)
	}
	if c.Provider.BaseURL != "" {
		if u, err := url.Parse(c.Provider.BaseURL); err != nil || u.Scheme == "" || u.Host == "" {
			return fmt.Errorf("%s_BASE_URL is not a valid absolute URL", prefix)
		}
	}
	return nil
}
