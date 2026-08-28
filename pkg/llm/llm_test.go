package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// scrubProviderEnv clears the environment variables the goai SDK falls
// back to when an option is not supplied. Without this a developer's real
// OPENAI_API_KEY or OPENAI_BASE_URL would leak into these tests — either
// making one pass for the wrong reason or, worse, sending a request to
// the real API.
func scrubProviderEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"OPENAI_API_KEY", "OPENAI_BASE_URL",
		"ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL",
		"GOOGLEAI_API_KEY", "GOOGLE_API_KEY", "GEMINI_API_KEY",
		"OLLAMA_BASE_URL", "OLLAMA_HOST",
	} {
		t.Setenv(k, "")
	}
}

func TestNewSupportsEveryConfiguredProvider(t *testing.T) {
	// Must match the providers pkg/config accepts, or a config the
	// validator allows would fail at client construction.
	for _, name := range []string{"openai", "anthropic", "googleai", "ollama"} {
		t.Run(name, func(t *testing.T) {
			scrubProviderEnv(t)

			c, err := New(name, Config{
				APIKey:       "test-key",
				Model:        "test-model",
				SystemPrompt: "be brief",
				MaxTokens:    256,
			})
			if err != nil {
				t.Fatalf("New(%q): %v", name, err)
			}
			if c.model == nil {
				t.Errorf("New(%q): model is nil", name)
			}
			if c.systemPrompt != "be brief" {
				t.Errorf("systemPrompt = %q, want %q", c.systemPrompt, "be brief")
			}
			if c.maxTokens != 256 {
				t.Errorf("maxTokens = %d, want 256", c.maxTokens)
			}
			if got := c.model.ModelID(); got != "test-model" {
				t.Errorf("ModelID() = %q, want %q", got, "test-model")
			}
		})
	}
}

func TestNewRejectsUnknownProvider(t *testing.T) {
	scrubProviderEnv(t)

	_, err := New("hotdog", Config{Model: "m"})
	if err == nil {
		t.Fatal("New with an unknown provider: got nil error, want failure")
	}
	if !strings.Contains(err.Error(), "hotdog") {
		t.Errorf("error = %q, want it to name the provider", err)
	}
}

// A base URL override is what lets the openai path target any
// OpenAI-compatible provider, so it has to actually reach the override
// rather than api.openai.com.
func TestBaseURLOverrideIsHonoredForOpenAI(t *testing.T) {
	scrubProviderEnv(t)

	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		writeResponsesResult(w, "hi")
	}))
	defer srv.Close()

	c, err := New("openai", Config{APIKey: "test-key", Model: "test-model", BaseURL: srv.URL})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := c.GenerateCompletion(context.Background(), "emoji name: tada"); err != nil {
		t.Fatalf("GenerateCompletion: %v", err)
	}
	if gotPath == "" {
		t.Error("request never reached the override base URL")
	}
}

// writeResponsesResult writes a minimal OpenAI Responses API payload
// carrying one text output.
func writeResponsesResult(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{
	  "id": "resp_test",
	  "model": "test-model",
	  "output": [
	    {"type": "message", "content": [{"type": "output_text", "text": %s}]}
	  ]
	}`, mustJSON(text))
}

func mustJSON(v string) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// newFakeProvider starts a stub OpenAI-compatible server, returning the
// client and a func that yields the last request body it received.
func newFakeProvider(t *testing.T, cfg Config, handler http.HandlerFunc) (*GoAIClient, func() map[string]any) {
	t.Helper()
	scrubProviderEnv(t)

	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
			return
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("unmarshal request body %q: %v", raw, err)
			return
		}
		handler(w, r)
	}))
	t.Cleanup(srv.Close)

	cfg.BaseURL = srv.URL
	if cfg.Model == "" {
		cfg.Model = "test-model"
	}
	if cfg.APIKey == "" {
		cfg.APIKey = "test-key"
	}
	c, err := New("openai", cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c, func() map[string]any { return body }
}

func TestGenerateCompletionReturnsProviderText(t *testing.T) {
	c, _ := newFakeProvider(t, Config{}, func(w http.ResponseWriter, _ *http.Request) {
		writeResponsesResult(w, "tada energy fr")
	})

	got, err := c.GenerateCompletion(context.Background(), "emoji name: tada")
	if err != nil {
		t.Fatalf("GenerateCompletion: %v", err)
	}
	if got != "tada energy fr" {
		t.Errorf("GenerateCompletion = %q, want %q", got, "tada energy fr")
	}
}

// The system prompt and token cap are the two settings an operator can
// tune, so they have to reach the provider rather than being dropped on
// the floor.
func TestGenerateCompletionForwardsSystemPromptAndMaxTokens(t *testing.T) {
	c, request := newFakeProvider(t,
		Config{SystemPrompt: "be edgy", MaxTokens: 512},
		func(w http.ResponseWriter, _ *http.Request) { writeResponsesResult(w, "ok") })

	if _, err := c.GenerateCompletion(context.Background(), "emoji name: tada"); err != nil {
		t.Fatalf("GenerateCompletion: %v", err)
	}

	body := request()
	if got := body["instructions"]; got != "be edgy" {
		t.Errorf("instructions = %v, want %q", got, "be edgy")
	}
	if got := body["max_output_tokens"]; got != float64(512) {
		t.Errorf("max_output_tokens = %v, want 512", got)
	}
	if got := body["model"]; got != "test-model" {
		t.Errorf("model = %v, want %q", got, "test-model")
	}
	// The prompt must actually be in the payload somewhere.
	raw, err := json.Marshal(body["input"])
	if err != nil {
		t.Fatalf("marshal input: %v", err)
	}
	if !strings.Contains(string(raw), "emoji name: tada") {
		t.Errorf("input does not carry the prompt: %s", raw)
	}
}

// Unset values must be omitted rather than sent as empty or zero, which
// some OpenAI-compatible providers reject outright.
func TestGenerateCompletionOmitsUnsetOptions(t *testing.T) {
	c, request := newFakeProvider(t, Config{},
		func(w http.ResponseWriter, _ *http.Request) { writeResponsesResult(w, "ok") })

	if _, err := c.GenerateCompletion(context.Background(), "emoji name: tada"); err != nil {
		t.Fatalf("GenerateCompletion: %v", err)
	}

	body := request()
	if _, ok := body["instructions"]; ok {
		t.Errorf("instructions present with no system prompt: %v", body["instructions"])
	}
	if _, ok := body["max_output_tokens"]; ok {
		t.Errorf("max_output_tokens present with MaxTokens=0: %v", body["max_output_tokens"])
	}
}

// The notifier rolls back its MarkSeen on an LLM error, so the error has
// to surface rather than being swallowed into an empty completion.
//
// Uses a 400 rather than a 500 deliberately: goai retries 5xx internally
// with exponential backoff, which takes ~8s to exhaust and would make
// this test the slowest in the suite for no extra coverage. That retry
// budget is also why the notifier's 30s eventTimeout is not as generous
// as it looks — a persistently failing provider spends most of it inside
// the SDK.
func TestGenerateCompletionSurfacesProviderErrors(t *testing.T) {
	c, _ := newFakeProvider(t, Config{}, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"message":"model not found"}}`))
	})

	got, err := c.GenerateCompletion(context.Background(), "emoji name: tada")
	if err == nil {
		t.Fatal("GenerateCompletion on a 500: got nil error, want failure")
	}
	if got != "" {
		t.Errorf("GenerateCompletion returned %q alongside an error, want \"\"", got)
	}
}

// A per-event timeout is what stops a stalled provider wedging a worker,
// so cancellation has to be observed.
func TestGenerateCompletionRespectsContextCancellation(t *testing.T) {
	c, _ := newFakeProvider(t, Config{}, func(w http.ResponseWriter, _ *http.Request) {
		writeResponsesResult(w, "never read")
	})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := c.GenerateCompletion(ctx, "emoji name: tada"); err == nil {
		t.Error("GenerateCompletion with a cancelled context: got nil error, want failure")
	}
}
