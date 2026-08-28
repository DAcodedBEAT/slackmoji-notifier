package cmd

import (
	"context"
	"errors"
	"fmt"
	"os/signal"
	"syscall"
	"time"

	"github.com/rs/zerolog/log"
	"github.com/spf13/cobra"

	"github.com/particledecay/slackmoji-notifier/internal/notifier"
	"github.com/particledecay/slackmoji-notifier/pkg/config"
	"github.com/particledecay/slackmoji-notifier/pkg/llm"
	"github.com/particledecay/slackmoji-notifier/pkg/slack"
	"github.com/particledecay/slackmoji-notifier/pkg/store"
)

var listenCmd = &cobra.Command{
	Use:   "listen",
	Short: "Listen for new emoji events in Slack",
	Long:  `Start listening for new emoji events in the configured Slack workspace and send notifications.`,
	RunE:  runListen,
}

func init() {
	rootCmd.AddCommand(listenCmd)
}

// llmConfig maps the app's env-derived config onto the llm package's own
// Config, keeping pkg/llm free of any dependency on how this binary
// happens to be configured.
//
// Pure and separate from createLLMClient so the mapping is testable:
// APIKey, Model, BaseURL and SystemPrompt are all strings, so
// transposing two of them compiles cleanly and fails only when a
// request is made.
func llmConfig(cfg *config.Config) llm.Config {
	return llm.Config{
		APIKey:       cfg.Provider.APIKey,
		Model:        cfg.Provider.Model,
		BaseURL:      cfg.Provider.BaseURL,
		SystemPrompt: cfg.SystemPrompt,
		MaxTokens:    cfg.Provider.MaxTokens,
	}
}

func createLLMClient(cfg *config.Config) (llm.LLMClient, error) {
	return llm.New(cfg.LLMProvider, llmConfig(cfg))
}

func createEmojiStore(cfg *config.Config) (store.EmojiStore, error) {
	if cfg.SQLitePath == "" {
		log.Info().Msg("using in-memory emoji store (not persistent, not HA-safe)")
		return store.NewMemory(), nil
	}
	log.Info().Str("path", cfg.SQLitePath).Msg("using sqlite emoji store")
	return store.NewSQLite(cfg.SQLitePath)
}

func runListen(cmd *cobra.Command, args []string) error {
	log.Debug().Msg("starting listen command")

	cfg := config.New()
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("invalid configuration: %w", err)
	}

	llmClient, err := createLLMClient(cfg)
	if err != nil {
		return fmt.Errorf("failed to create LLM client: %w", err)
	}

	emojiStore, err := createEmojiStore(cfg)
	if err != nil {
		return fmt.Errorf("failed to create emoji store: %w", err)
	}
	defer func() {
		if err := emojiStore.Close(); err != nil {
			log.Error().Err(err).Msg("failed to close emoji store")
		}
	}()

	slackClient, err := slack.NewClient(
		slack.WithAPIToken(cfg.Slack.BotToken, cfg.Slack.AppToken),
		slack.WithChannel(cfg.Slack.Channel),
	)
	if err != nil {
		return fmt.Errorf("failed to create Slack client: %w", err)
	}

	// Construct the notifier first so its HandleEvent method is a valid
	// callable, then wire it into the slack client. Avoids the fragile
	// "closure over an uninitialized *Notifier" pattern.
	n := notifier.New(llmClient, slackClient, emojiStore, cfg.Slack.LogOnly)
	slackClient.SetEventHandler(n.HandleEvent)
	// Without this the client falls back to a single worker, because it
	// cannot otherwise tell which events must stay ordered.
	slackClient.SetPartitionKey(notifier.PartitionKey)
	// Drain background sync goroutines before the store closes. Bound
	// the drain so a stuck emoji.list doesn't outlive k8s
	// terminationGracePeriodSeconds.
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := n.Shutdown(shutdownCtx); err != nil {
			log.Warn().Err(err).Msg("notifier shutdown drain incomplete")
		}
	}()

	// signal.NotifyContext handles SIGINT/SIGTERM cleanly, including
	// resetting the signal handler on ctx release so a second signal is
	// delivered normally (i.e. terminates the process).
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Optional HTTP health server, which also carries /metrics. Empty
	// HEALTH_ADDR disables both.
	if cfg.HealthAddr != "" {
		shutdownHealth, err := startHealthServer(cfg.HealthAddr, slackClient, cfg.MetricsEnabled)
		if err != nil {
			return fmt.Errorf("failed to start health server on %s: %w", cfg.HealthAddr, err)
		}
		defer func() {
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := shutdownHealth(shutdownCtx); err != nil {
				log.Error().Err(err).Msg("health server shutdown error")
			}
		}()
	}

	// Bootstrap sync BEFORE the socket connects, so replayed events
	// from Slack don't race a still-empty store and fire spurious "new
	// emoji" notifications for the workspace's existing set. If the
	// user signals shutdown during bootstrap, skip Listen and exit.
	n.Sync(ctx)
	if ctx.Err() != nil {
		log.Info().Msg("shutdown signalled during bootstrap; exiting before listen")
		return nil
	}

	log.Info().Msg("starting event listener")
	err = slackClient.ListenForEvents(ctx)
	if err != nil && !errors.Is(err, context.Canceled) {
		log.Error().Err(err).Msg("event listener stopped with error")
	}
	log.Info().Msg("shutting down")
	return err
}
