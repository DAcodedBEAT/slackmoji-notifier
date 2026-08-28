package cmd

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/particledecay/slackmoji-notifier/pkg/config"
	"github.com/particledecay/slackmoji-notifier/pkg/llm"
	"github.com/particledecay/slackmoji-notifier/pkg/store"
)

func TestCreateLLMClientSupportedProviders(t *testing.T) {
	for _, provider := range []string{"openai", "anthropic", "googleai", "ollama"} {
		t.Run(provider, func(t *testing.T) {
			cfg := &config.Config{
				LLMProvider:  provider,
				SystemPrompt: "be terse",
				Provider: config.APIProvider{
					APIKey:    "test-key",
					Model:     "test-model",
					BaseURL:   "http://localhost:11434",
					MaxTokens: 1024,
				},
			}

			client, err := createLLMClient(cfg)
			if err != nil {
				t.Fatalf("createLLMClient(%q): %v", provider, err)
			}
			if client == nil {
				t.Errorf("createLLMClient(%q) returned a nil client", provider)
			}
		})
	}
}

func TestCreateLLMClientRejectsUnknownProvider(t *testing.T) {
	_, err := createLLMClient(&config.Config{LLMProvider: "hotdog"})
	if err == nil {
		t.Fatal("createLLMClient: got nil error, want failure")
	}
	if !strings.Contains(err.Error(), "hotdog") {
		t.Errorf("error = %q, want it to name the provider", err)
	}
}

func TestCreateEmojiStoreSelectsBackend(t *testing.T) {
	t.Run("memory when no path", func(t *testing.T) {
		s, err := createEmojiStore(&config.Config{})
		if err != nil {
			t.Fatalf("createEmojiStore: %v", err)
		}
		defer func() { _ = s.Close() }()
		if _, ok := s.(*store.MemoryStore); !ok {
			t.Errorf("got %T, want *store.MemoryStore", s)
		}
	})

	t.Run("sqlite when path set", func(t *testing.T) {
		cfg := &config.Config{SQLitePath: filepath.Join(t.TempDir(), "emoji.db")}
		s, err := createEmojiStore(cfg)
		if err != nil {
			t.Fatalf("createEmojiStore: %v", err)
		}
		defer func() { _ = s.Close() }()
		if _, ok := s.(*store.SQLiteStore); !ok {
			t.Errorf("got %T, want *store.SQLiteStore", s)
		}
	})

	t.Run("propagates sqlite failure", func(t *testing.T) {
		// A path whose parent is a regular file cannot be created.
		blocker := filepath.Join(t.TempDir(), "file")
		s, err := createEmojiStore(&config.Config{SQLitePath: blocker})
		if err != nil {
			t.Fatalf("createEmojiStore on fresh path: %v", err)
		}
		if err := s.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}

		if _, err := createEmojiStore(&config.Config{SQLitePath: filepath.Join(blocker, "child.db")}); err == nil {
			t.Error("createEmojiStore under a regular file: got nil error, want failure")
		}
	})
}

// runListen must refuse to start on invalid config rather than dialing
// Slack with empty credentials.
func TestRunListenRejectsInvalidConfig(t *testing.T) {
	for _, k := range []string{
		"SLACK_BOT_TOKEN", "SLACK_APP_TOKEN", "SLACK_CHANNEL",
		"LLM_PROVIDER", "OPENAI_API_KEY",
	} {
		t.Setenv(k, "")
	}

	err := runListen(listenCmd, nil)
	if err == nil {
		t.Fatal("runListen: got nil error, want a config failure")
	}
	if !strings.Contains(err.Error(), "invalid configuration") {
		t.Errorf("error = %q, want it to report invalid configuration", err)
	}
}

// Every field of the mapping at once: they are same-typed, so a
// transposition compiles cleanly and shows up only at request time.
func TestLLMConfigMapsEveryField(t *testing.T) {
	cfg := &config.Config{LLMProvider: "openai", SystemPrompt: "be edgy"}
	cfg.Provider = config.APIProvider{
		APIKey:    "sk-test",
		Model:     "gpt-test-model",
		BaseURL:   "https://example.invalid/v1",
		MaxTokens: 321,
	}

	want := llm.Config{
		APIKey:       "sk-test",
		Model:        "gpt-test-model",
		BaseURL:      "https://example.invalid/v1",
		SystemPrompt: "be edgy",
		MaxTokens:    321,
	}
	if got := llmConfig(cfg); got != want {
		t.Errorf("llmConfig() = %+v, want %+v", got, want)
	}
}
