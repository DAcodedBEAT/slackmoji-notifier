package config

import (
	"strings"
	"testing"
)

// setEnv points the process env at exactly the supplied variables for
// the duration of the test. Anything the config package reads and the
// caller did not set is guaranteed unset, so a developer's real
// OPENAI_API_KEY can't make a test pass.
func setEnv(t *testing.T, vars map[string]string) {
	t.Helper()
	known := []string{
		"SLACK_BOT_TOKEN", "SLACK_APP_TOKEN", "SLACK_CHANNEL", "SLACK_LOG_ONLY",
		"SQLITE_PATH", "HEALTH_ADDR", "METRICS_ENABLED", "LLM_PROVIDER", "LLM_SYSTEM_PROMPT",
		"OPENAI_API_KEY", "OPENAI_MODEL", "OPENAI_MAX_TOKENS", "OPENAI_BASE_URL",
		"ANTHROPIC_API_KEY", "ANTHROPIC_MODEL", "ANTHROPIC_MAX_TOKENS", "ANTHROPIC_BASE_URL",
		"GOOGLEAI_API_KEY", "GOOGLEAI_MODEL", "GOOGLEAI_MAX_TOKENS", "GOOGLEAI_BASE_URL",
		"OLLAMA_MODEL", "OLLAMA_BASE_URL",
	}
	for _, k := range known {
		t.Setenv(k, "")
	}
	for k, v := range vars {
		t.Setenv(k, v)
	}
}

// validSlack is the minimum Slack config every valid setup needs.
func validSlack(extra map[string]string) map[string]string {
	vars := map[string]string{
		"SLACK_BOT_TOKEN": "xoxb-test",
		"SLACK_APP_TOKEN": "xapp-test",
		"SLACK_CHANNEL":   "#emoji",
	}
	for k, v := range extra {
		vars[k] = v
	}
	return vars
}

func TestNewAppliesDefaults(t *testing.T) {
	setEnv(t, validSlack(nil))
	c := New()

	if c.LLMProvider != defaultLLMProvider {
		t.Errorf("LLMProvider = %q, want %q", c.LLMProvider, defaultLLMProvider)
	}
	if c.Provider.Model != defaultOpenAIModel {
		t.Errorf("Provider.Model = %q, want %q", c.Provider.Model, defaultOpenAIModel)
	}
	if c.Provider.MaxTokens != defaultOpenAIMaxTokens {
		t.Errorf("Provider.MaxTokens = %d, want %d", c.Provider.MaxTokens, defaultOpenAIMaxTokens)
	}
	if c.SystemPrompt != strings.TrimSpace(defaultSystemPrompt) {
		t.Error("SystemPrompt was not the trimmed default")
	}
	if c.SQLitePath != "" {
		t.Errorf("SQLitePath = %q, want empty (memory store)", c.SQLitePath)
	}
	if c.Slack.LogOnly {
		t.Error("Slack.LogOnly = true, want false by default")
	}
}

func TestNewReadsSlackAndRuntimeSettings(t *testing.T) {
	setEnv(t, validSlack(map[string]string{
		"SLACK_LOG_ONLY": "true",
		"SQLITE_PATH":    "/data/emoji.db",
		"HEALTH_ADDR":    ":9090",
	}))
	c := New()

	if c.Slack.BotToken != "xoxb-test" {
		t.Errorf("BotToken = %q", c.Slack.BotToken)
	}
	if c.Slack.Channel != "#emoji" {
		t.Errorf("Channel = %q", c.Slack.Channel)
	}
	if !c.Slack.LogOnly {
		t.Error("LogOnly = false, want true")
	}
	if c.SQLitePath != "/data/emoji.db" {
		t.Errorf("SQLitePath = %q", c.SQLitePath)
	}
	if c.HealthAddr != ":9090" {
		t.Errorf("HealthAddr = %q", c.HealthAddr)
	}
}

func TestNewLoadsSelectedProviderOnly(t *testing.T) {
	setEnv(t, validSlack(map[string]string{
		"LLM_PROVIDER":      "anthropic",
		"ANTHROPIC_API_KEY": "sk-ant-test",
		"OPENAI_API_KEY":    "sk-openai-should-be-ignored",
	}))
	c := New()

	if c.Provider.APIKey != "sk-ant-test" {
		t.Errorf("Provider.APIKey = %q, want the anthropic key", c.Provider.APIKey)
	}
	if c.Provider.Model != defaultAnthropicModel {
		t.Errorf("Provider.Model = %q, want %q", c.Provider.Model, defaultAnthropicModel)
	}
	// The OPENAI_API_KEY in the environment must be ignored entirely:
	// only the selected provider's variables are read.
	if c.Provider.APIKey == "sk-openai-should-be-ignored" {
		t.Error("Provider.APIKey picked up the unselected provider's key")
	}
}

func TestNewOllamaDefaults(t *testing.T) {
	setEnv(t, validSlack(map[string]string{"LLM_PROVIDER": "ollama"}))
	c := New()

	if c.Provider.Model != defaultOllamaModel {
		t.Errorf("Provider.Model = %q, want %q", c.Provider.Model, defaultOllamaModel)
	}
	if c.Provider.BaseURL != defaultOllamaBaseURL {
		t.Errorf("Provider.BaseURL = %q, want %q", c.Provider.BaseURL, defaultOllamaBaseURL)
	}
}

func TestNewOpenAIBaseURLOverride(t *testing.T) {
	setEnv(t, validSlack(map[string]string{
		"OPENAI_API_KEY":  "sk-test",
		"OPENAI_BASE_URL": "https://api.groq.com/openai/v1",
		"OPENAI_MODEL":    "llama-3.3-70b",
	}))
	c := New()

	if c.Provider.BaseURL != "https://api.groq.com/openai/v1" {
		t.Errorf("Provider.BaseURL = %q", c.Provider.BaseURL)
	}
	if c.Provider.Model != "llama-3.3-70b" {
		t.Errorf("Provider.Model = %q", c.Provider.Model)
	}
}

// An unknown provider must survive New() unchanged so Validate can
// report it, rather than being silently rewritten to the default.
func TestNewKeepsUnknownProviderForValidate(t *testing.T) {
	setEnv(t, validSlack(map[string]string{"LLM_PROVIDER": "hotdog"}))
	c := New()

	if c.LLMProvider != "hotdog" {
		t.Errorf("LLMProvider = %q, want it preserved verbatim", c.LLMProvider)
	}
	err := c.Validate()
	if err == nil {
		t.Fatal("Validate: got nil error, want failure for an unknown provider")
	}
	if !strings.Contains(err.Error(), "hotdog") {
		t.Errorf("Validate error = %q, want it to name the bad provider", err)
	}
}

func TestEnvIntFallsBackOnGarbage(t *testing.T) {
	setEnv(t, validSlack(map[string]string{
		"OPENAI_API_KEY":    "sk-test",
		"OPENAI_MAX_TOKENS": "not-a-number",
	}))
	c := New()

	if c.Provider.MaxTokens != defaultOpenAIMaxTokens {
		t.Errorf("MaxTokens = %d, want the default %d after a parse failure", c.Provider.MaxTokens, defaultOpenAIMaxTokens)
	}
}

func TestEnvIntHonoursValidValue(t *testing.T) {
	setEnv(t, validSlack(map[string]string{
		"OPENAI_API_KEY":    "sk-test",
		"OPENAI_MAX_TOKENS": "77",
	}))
	if got := New().Provider.MaxTokens; got != 77 {
		t.Errorf("MaxTokens = %d, want 77", got)
	}
}

func TestEnvBoolFallsBackOnGarbage(t *testing.T) {
	setEnv(t, validSlack(map[string]string{"SLACK_LOG_ONLY": "yes-please"}))
	if New().Slack.LogOnly {
		t.Error("LogOnly = true, want the false default after a parse failure")
	}
}

func TestSystemPromptOverride(t *testing.T) {
	setEnv(t, validSlack(map[string]string{
		"OPENAI_API_KEY":    "sk-test",
		"LLM_SYSTEM_PROMPT": "  be terse  ",
	}))
	if got := New().SystemPrompt; got != "be terse" {
		t.Errorf("SystemPrompt = %q, want %q", got, "be terse")
	}
}

func TestValidate(t *testing.T) {
	for _, tc := range []struct {
		name    string
		env     map[string]string
		wantErr string
	}{
		{
			name:    "missing bot token",
			env:     map[string]string{"SLACK_APP_TOKEN": "x", "SLACK_CHANNEL": "#c", "OPENAI_API_KEY": "k"},
			wantErr: "SLACK_BOT_TOKEN",
		},
		{
			name:    "missing app token",
			env:     map[string]string{"SLACK_BOT_TOKEN": "x", "SLACK_CHANNEL": "#c", "OPENAI_API_KEY": "k"},
			wantErr: "SLACK_APP_TOKEN",
		},
		{
			name:    "missing channel",
			env:     map[string]string{"SLACK_BOT_TOKEN": "x", "SLACK_APP_TOKEN": "x", "OPENAI_API_KEY": "k"},
			wantErr: "SLACK_CHANNEL",
		},
		{
			name:    "malformed base url",
			env:     validSlack(map[string]string{"OPENAI_API_KEY": "k", "OPENAI_BASE_URL": "not a url"}),
			wantErr: "OPENAI_BASE_URL",
		},
		{
			name:    "openai without key",
			env:     validSlack(nil),
			wantErr: "OPENAI_API_KEY",
		},
		{
			name:    "anthropic without key",
			env:     validSlack(map[string]string{"LLM_PROVIDER": "anthropic"}),
			wantErr: "ANTHROPIC_API_KEY",
		},
		{
			name:    "googleai without key",
			env:     validSlack(map[string]string{"LLM_PROVIDER": "googleai"}),
			wantErr: "GOOGLEAI_API_KEY",
		},
		{
			name: "openai with key",
			env:  validSlack(map[string]string{"OPENAI_API_KEY": "sk-test"}),
		},
		{
			name: "ollama needs no key",
			env:  validSlack(map[string]string{"LLM_PROVIDER": "ollama"}),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setEnv(t, tc.env)
			err := New().Validate()

			if tc.wantErr == "" {
				if err != nil {
					t.Errorf("Validate: %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("Validate: got nil error, want one mentioning %q", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("Validate error = %q, want it to mention %q", err, tc.wantErr)
			}
		})
	}
}

// Metrics default on: an operator who never sets the variable should
// still get an observable process.
func TestMetricsEnabledDefaultsTrue(t *testing.T) {
	setEnv(t, validSlack(map[string]string{"OPENAI_API_KEY": "sk-test"}))
	if c := New(); !c.MetricsEnabled {
		t.Error("MetricsEnabled = false with METRICS_ENABLED unset, want true")
	}
}

func TestMetricsEnabledCanBeDisabled(t *testing.T) {
	setEnv(t, validSlack(map[string]string{
		"OPENAI_API_KEY":  "sk-test",
		"METRICS_ENABLED": "false",
	}))
	if c := New(); c.MetricsEnabled {
		t.Error("MetricsEnabled = true with METRICS_ENABLED=false")
	}
}

// A typo must not silently turn metrics off.
func TestMetricsEnabledFallsBackOnUnparseableValue(t *testing.T) {
	setEnv(t, validSlack(map[string]string{
		"OPENAI_API_KEY":  "sk-test",
		"METRICS_ENABLED": "yes-please",
	}))
	if c := New(); !c.MetricsEnabled {
		t.Error("MetricsEnabled = false for an unparseable value, want the true default")
	}
}
