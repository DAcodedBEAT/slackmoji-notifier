<p align="center">
  <h1 align="center">Slackmoji Notifier</h1>
  <p align="center"><img src="assets/logo.png" width="128px" height="128px"></p>
  <p align="center">A fun and interactive Slack bot that notifies users about new emoji additions with AI-generated descriptions.</p>
</p>

## Description

Slackmoji Notifier is a Slack bot that monitors your workspace for new emoji additions. When a new emoji is added, it uses an LLM provider to generate a fun, creative description and sends a notification to a specified Slack channel.

## Features

- Real-time monitoring of new emoji additions in your Slack workspace
- AI-generated descriptions for each new emoji using an LLM provider
- Customizable Slack channel for notifications
- Easy deployment using Helm charts for Kubernetes
- Block Kit message layouts with image alt text
- Prometheus metrics and liveness/readiness endpoints

## Example

![Example](assets/example.png)

## Installation

### Prerequisites

- Kubernetes cluster
- Helm 3+
- Slack Bot Token and App Token
- API Key for your chosen LLM provider (OpenAI, Anthropic, Google AI, or Ollama setup)

### Helm Chart Installation

Install the chart:

```sh
helm install slackmoji-notifier ./chart \
  --set secret.slack.botToken="your-slack-bot-token" \
  --set secret.slack.appToken="your-slack-app-token" \
  --set slack.channel="#your-notification-channel" \
  --set secret.openai.apiKey="your-openai-api-key" \
  --set llm.openai.model="your-preferred-gpt-model" \
  --set verbose=true
```

Credentials go under `secret.*` (they are rendered into a Secret) while
model settings go under `llm.*`. The values schema rejects unknown
top-level keys, so a misplaced `--set openai.apiKey=...` fails at install
instead of starting a pod without a key. The container runs as a non-root
user (uid 10001) with a read-only root filesystem.

### Run it locally

Clone the repository and install dependencies

```sh
git clone https://github.com/particledecay/slackmoji-notifier
go mod download
```

Build and run the application. `listen` is the subcommand that starts the
bot; the bare binary just prints help.

```sh
go build -o slackmoji-notifier .
./slackmoji-notifier listen
```

Set the environment variables from [Configuration](#configuration) first —
at minimum `SLACK_BOT_TOKEN`, `SLACK_APP_TOKEN`, `SLACK_CHANNEL` and your
provider's API key. Add `--verbose` for debug logging.

### Run it with Docker Compose

If you prefer to run Slackmoji Notifier using Docker Compose, follow these steps:

1. Set the required environment variables, either by creating a `.env` file or exporting them directly (see [`config.go`](pkg/config/config.go) for the full list).

2. Launch the container:
    ```sh
    docker-compose up -d
    ```

This will pull the latest pre-built image and run the application in a Docker container. Copy [`.env.example`](.env.example) to `.env` and fill it in first. The bot will automatically restart unless stopped.

#### Manually building the image

If you want to build the Docker image locally instead of using the pre-built one (to test changes), run:
```sh
docker-compose up --build -d
```

## Configuration

Key configuration options:

- Helm values
    - `slack.channel`: The Slack channel where notifications will be sent
    - `secret.slack.botToken`: Your Slack Bot Token (required)
    - `secret.slack.appToken`: Your Slack App Token (required)
    - `secret.createSecret` / `secret.secretName`: Set `createSecret=false` and `secretName` to use a Secret you manage yourself.
    - `llm.provider`: The LLM provider to use (`openai`, `anthropic`, `googleai`, or `ollama`). Defaults to `openai`.
    - `llm.openai.model`: The OpenAI model to use (e.g., `gpt-5-nano`).
    - `llm.openai.maxTokens`: Maximum tokens for OpenAI responses (default: 1024).
    - `llm.anthropic.model`: The Anthropic model to use (e.g., `claude-haiku-4-5-20251001`).
    - `llm.anthropic.maxTokens`: Maximum tokens for Anthropic responses (default: 1024).
    - `llm.googleai.model`: The Google AI model to use (e.g., `gemini-2.5-flash-lite`).
    - `llm.googleai.maxTokens`: Maximum tokens for Google AI responses (default: 1024).
    - `llm.ollama.model`: The Ollama model to use (e.g., `llama3.2:1b`).
    - `llm.ollama.baseURL`: The base URL for the Ollama API (e.g., `http://localhost:11434`).
    - `llm.systemPrompt`: Custom system prompt for all LLM providers (optional).
    - `secret.openai.apiKey` / `secret.anthropic.apiKey` / `secret.googleai.apiKey`: API key for the selected provider
    - `persistence.enabled`: Keep emoji state in SQLite on a PVC (default: false). Uses a Recreate rollout and requires `replicaCount: 1`.
    - `logFormat`: `json` (default) or `console`
    - `verbose`: Enable verbose logging (default: false)
- Environment variables
    - `SLACK_CHANNEL`: The Slack channel where notifications will be sent
    - `SLACK_BOT_TOKEN`: Your Slack Bot Token
    - `SLACK_APP_TOKEN`: Your Slack App Token
    - `SLACK_LOG_ONLY`: Optional boolean. When true log event instead of sending Slack messages. Useful for debugging and lower environments.
    - `LLM_SYSTEM_PROMPT`: Custom system prompt for all LLM providers (optional).
    - `LLM_PROVIDER`: The LLM provider to use (`openai`, `anthropic`, `googleai`, or `ollama`). Defaults to `openai`.
    - `OPENAI_API_KEY`: Your OpenAI API Key
    - `OPENAI_MODEL`: The OpenAI model to use (e.g., `gpt-5-nano`).
    - `OPENAI_MAX_TOKENS`: Maximum tokens for OpenAI responses (default: 1024).
    - `OPENAI_BASE_URL`: Override the OpenAI endpoint. Set to point at any OpenAI-compatible provider (Groq, DeepSeek, OpenRouter, Together, vLLM, LM Studio, etc.). Leave unset to use `https://api.openai.com/v1`.
    - `ANTHROPIC_API_KEY`: Your Anthropic API Key
    - `ANTHROPIC_MODEL`: The Anthropic model to use (e.g., `claude-haiku-4-5-20251001`).
    - `ANTHROPIC_MAX_TOKENS`: Maximum tokens for Anthropic responses (default: 1024).
    - `GOOGLEAI_API_KEY`: Your Google AI API Key
    - `GOOGLEAI_MODEL`: The Google AI model to use (e.g., `gemini-2.5-flash-lite`).
    - `GOOGLEAI_MAX_TOKENS`: Maximum tokens for Google AI responses (default: 1024).
    - `OLLAMA_MODEL`: The Ollama model to use (e.g., `llama3.2:1b`).
    - `OLLAMA_BASE_URL`: The base URL for the Ollama API (e.g., `http://localhost:11434`).
    - `SQLITE_PATH`: Optional path to a sqlite database for persisting "known emoji" state. When unset, an in-memory store is used and state is lost on restart (the bot will re-fire notifications for every emoji it sees after a restart). The parent directory is created automatically.
    - `HEALTH_ADDR`: HTTP listen address for `/healthz`, `/readyz` and `/metrics`. Empty disables the server. The application default is empty (opt-in) but the shipped Docker image sets `HEALTH_ADDR=":8080"` so `docker run` / helm work out of the box. Override to another port or empty to disable.
    - `LOG_FORMAT`: Set to `json` for structured, one-object-per-line logs that a log aggregator can parse. Any other value (including unset) uses the human-readable console format. The helm chart defaults this to `json`.
    - `METRICS_ENABLED`: Serve Prometheus metrics at `/metrics` (default: `true`). Only meaningful when `HEALTH_ADDR` is set, since the endpoint shares that listener.

### Health endpoints

When `HEALTH_ADDR` is set, the bot serves:

- `GET /healthz` — always returns 200 while the process is running. Use as a k8s **liveness** probe. Do NOT gate this on Slack reachability; that would restart the pod during Slack outages.
- `GET /readyz` — returns 200 when the Slack socket-mode connection is up, 503 otherwise. Use as a k8s **readiness** (and optionally **startup**) probe so k8s only routes traffic to a pod that can actually process events.
- `GET /metrics` — Prometheus text exposition, unless `METRICS_ENABLED=false`.

### Metrics

`/metrics` shares the health server's port rather than opening a second
listener. The metric set contains no emoji names, tokens or message
contents — every label is drawn from a closed set (event type, outcome,
worker partition), so scraping it exposes nothing sensitive and cannot
grow the series count without bound.

| Metric | Type | What it tells you |
| --- | --- | --- |
| `slackmoji_socket_connected` | gauge | 1 while socket mode is up. Mirrors `/readyz`. |
| `slackmoji_socket_disconnects_total` | counter | Connection flapping. |
| `slackmoji_socket_events_received_total{type}` | counter | Inbound socket mode events. |
| `slackmoji_socket_ack_failures_total` | counter | Failed envelope acks; each means Slack will redeliver. |
| `slackmoji_event_queue_depth{partition}` | gauge | Events queued but not yet handled. |
| `slackmoji_event_queue_full_total{partition}` | counter | Backpressure: the receive loop had to block, pausing acks. |
| `slackmoji_events_dropped_total` | counter | Events acked then discarded at shutdown, i.e. lost notifications. |
| `slackmoji_handler_panics_total` | counter | Recovered handler panics; each is a dropped event. |
| `slackmoji_emoji_events_total{subtype}` | counter | `emoji_changed` events by `add`/`remove`/`rename`/`other`. |
| `slackmoji_notifications_total{result}` | counter | `sent`, `failed`, `duplicate`, `log_only`. |
| `slackmoji_rollbacks_total{reason}` | counter | Compensating store writes. **Non-zero means notifications are being missed.** |
| `slackmoji_llm_requests_total{result}` | counter | LLM calls by `ok`/`error`. |
| `slackmoji_llm_duration_seconds` | histogram | LLM latency, successes and failures alike. |
| `slackmoji_slack_messages_total{result}` | counter | `chat.postMessage` outcomes. |
| `slackmoji_store_errors_total{op}` | counter | Store failures by operation. |
| `slackmoji_reconciles_total{result}` | counter | `ok`, `error`, `list_error`, `empty`, `throttled`. |
| `slackmoji_reconcile_emojis` | gauge | Size of the last successful workspace listing. |
| `slackmoji_reconcile_duration_seconds` | histogram | `emoji.list` plus the store write. |
| `slackmoji_last_successful_reconcile_timestamp_seconds` | gauge | 0 if none has ever succeeded. Alert on staleness. |
| `slackmoji_build_info{version,commit}` | gauge | Always 1; carries build metadata as labels. |

The endpoint is served by `prometheus/client_golang` from its default
registry, so the standard `go_*` and `process_*` collectors come with it —
`go_goroutines` is the one to watch for a leak.

Two are worth alerting on directly:

- `rate(slackmoji_rollbacks_total[15m]) > 0` — an emoji was seen, marked
  known, and then un-marked because the notification failed. The bot
  looks healthy while silently missing announcements.
- `time() - slackmoji_last_successful_reconcile_timestamp_seconds > 3600`
  — reconciliation has been failing long enough that a restart would
  re-announce the whole workspace.

`slackmoji_event_queue_full_total` is the leading indicator for the one
saturation case: each worker partition buffers 64 events, and a full
partition makes the receive loop block, which pauses acks, which makes
Slack redeliver. It also logs at WARN when it happens.

### Reconciliation

On startup, and on every subsequent socket reconnect, the bot calls Slack's `emoji.list` API and absorbs the current workspace emojis into the store without sending notifications. This closes two gaps:

- **Cold start**: without reconciliation, replayed `emoji_changed` events for pre-existing emojis would fire "new emoji" notifications.
- **Reconnect**: events dropped during a network outage are absorbed silently when the socket comes back, instead of flooding the channel.

Reconciliation requires the `emoji:read` OAuth scope on the bot token. A missing scope is not fatal; it degrades to no reconciliation and is logged at WARN level.

### Shutdown behavior

On SIGTERM the bot drains in-flight work before exiting:

- The event dispatcher stops accepting new events.
- Events already acknowledged and queued are still handled (each under a 30s per-event timeout), bounded by a shared 15-second drain; anything left is cancelled.
- Any in-flight `emoji.list` reconciliation aborts as soon as the shutdown context is cancelled, bounded by a 15-second drain in `cmd/listen`.

For Kubernetes, set `terminationGracePeriodSeconds: 30` (or higher) so the pod isn't SIGKILL'd mid-drain. For Docker/Compose, the shipped `docker-compose.yml` sets `stop_grace_period: 30s`.

### Persistence

By default the bot keeps "known emoji" state in memory, so a restart
re-notifies for every emoji it observes again. Set `SQLITE_PATH` to a
writable file (e.g. `/data/slackmoji.db`) to persist state across
restarts.

In the helm chart, set `persistence.enabled=true` to provision a
PersistentVolumeClaim, mount it, and wire `SQLITE_PATH` through to the
container. State is **not** currently shared across replicas, so the
chart's schema requires `replicaCount: 1` whenever persistence is
enabled. With persistence on, the chart also defaults the deployment to
`strategy: Recreate`, because a ReadWriteOnce volume cannot attach to the
outgoing and incoming pod at the same time and a rolling update would
deadlock. Override via `strategy` if your storage class is ReadWriteMany.

The health server is controlled by `health.enabled` (default `true`) and
`health.port` (default `8080`), which together set `HEALTH_ADDR`, the
container port, and both probes. Setting `health.enabled=false` removes
all three.

Metrics are controlled by `metrics.enabled` (default `true`), which sets
`METRICS_ENABLED`. Because `/metrics` is served on the health server's
listener, the chart's schema rejects `metrics.enabled=true` together with
`health.enabled=false` rather than rendering an endpoint nothing serves.
`metrics.podAnnotations` (default `true`) adds the
`prometheus.io/{scrape,port,path}` pod annotations that annotation-based
scrapers use for discovery; turn it off if you use a ServiceMonitor or
PodMonitor instead.

Only the selected provider's settings are rendered into the deployment.
Setting `llm.provider=anthropic` emits `ANTHROPIC_*` and leaves the other
providers' variables out of the pod spec entirely, so `kubectl describe
pod` shows the configuration actually in effect.

For more configuration options, see the [values.yaml](./chart/values.yaml) file.

## Add a custom Slack bot to your workspace

The quickest route is the app manifest: at
[api.slack.com/apps](https://api.slack.com/apps) choose "Create New App" →
"From a manifest", pick your workspace, and paste
[`slack-manifest.yml`](./slack-manifest.yml). That sets the name, colour,
socket mode, the `emoji_changed` subscription and all four bot scopes in
one step. You still need to generate the two tokens (steps 7 and 9 below)
and add the icon from [assets/logo.png](./assets/logo.png).

To do it by hand instead:

1. Create a new Slack app at [api.slack.com/apps](https://api.slack.com/apps) and click "Create New App"
2. Choose "From scratch"
3. Give it a good name and select your workspace
4. Scroll down and give it the icon at [assets/logo.png](./assets/logo.png)
5. Give it the background color '#6c5994'
6. Click "Save Changes"
7. Click "Socket Mode" in the left sidebar
    1. Click "Enable Socket Mode" and click "Generate" in the popup (this is your `SLACK_APP_TOKEN`)
8. Click "Event Subscriptions" on the resulting page or the left sidebar
    1. Click "On" to enable
    2. Click "Subscribe to bot events"
    3. Click "Add Bot User Event"
    4. Select "emoji_changed"
    5. Click "Save Changes" at the bottom
9. Click "OAuth & Permissions" in the left sidebar
    1. Under "Bot Token Scopes" click "Add an OAuth Scope" and give it the following:
        - `channels:read`
        - `chat:write`
        - `chat:write.public`
        - `emoji:read`
    2. Under "OAuth Tokens" click "Install to <Workspace>" and click "Allow"
    3. Copy the "Bot User OAuth Token" (this is your `SLACK_BOT_TOKEN`)
10. Run the application locally (or within a Kubernetes cluster) and set `SLACK_CHANNEL` to any public channel

## Why?

Emojis are a fun and expressive part of Slack communication. Slackmoji Notifier adds an extra layer of enjoyment by:

- Ensuring no new emoji goes unnoticed
- Providing funny, sometimes nonsensical AI-generated sentences
- Encouraging emoji usage and creativity within your team

## Known Issues

Check out the [Issues](https://github.com/particledecay/slackmoji-notifier/issues) section or specifically [issues created by me](https://github.com/particledecay/slackmoji-notifier/issues?q=is:issue+is:open+sort:updated-desc+author:particledecay)

## Contributing

Contributions are welcome! Please feel free to submit a Pull Request.

## License

This project is licensed under the MIT License.
