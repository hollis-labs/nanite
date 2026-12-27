package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/hollis-labs/nanite/internal/provider/failure"
	"github.com/hollis-labs/nanite/internal/provider/keepalive"

	sdk "github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/packages/ssestream"
	llmcontracts "github.com/hollis-labs/libs/llm/core/llmcontracts"
	llmtypes "github.com/hollis-labs/libs/llm/core/llmtypes"
	"github.com/hollis-labs/nanite/internal/provider/toolargs"
)

// StreamChat implements llmcontracts.Provider.StreamChat. Mirrors the
// behavior of the deleted hand-rolled adapter:
//
//  1. Pre-flight: estimate request tokens (cache-aware), reject with
//     ErrRequestExceedsRateBudget when the request alone is bigger than the
//     observed per-minute window. Sleep when within budget after pacing.
//  2. Open the SDK stream via Messages.NewStreaming.
//  3. Translate SDK MessageStreamEventUnion events into internal
//     llmtypes.StreamEvents on a buffered channel; close on completion or
//     error.
//
// The middleware (option.WithMiddleware) handles header calibration and
// breaker state as the request flows through; this method just opens the
// stream and translates events.
func (c *Client) StreamChat(ctx context.Context, in llmtypes.ChatRequest) (<-chan llmtypes.StreamEvent, error) {
	if err := c.validateCacheTTLs(in); err != nil {
		return nil, err
	}
	api, err := c.client(ctx)
	if err != nil {
		return nil, err
	}

	model, err := resolveModel(in)
	if err != nil {
		return nil, err
	}
	reasoningCfg := llmcontracts.ReasoningConfigFromContext(ctx)
	effort := adaptiveEffort(ctx, model)
	interleavedThinking := effort == "" && c.thinkingBudget(ctx, reasoningCfg, model)
	params := c.buildRequestParams(ctx, in, model, interleavedThinking, reasoningCfg)

	// Marshal the params once so the rate-budget pre-flight estimate uses
	// the exact bytes the SDK will send. Same heuristic as the deleted
	// adapter: payload bytes / 4 minus the cacheable prefix.
	payload, marshalErr := json.Marshal(params)
	if marshalErr != nil {
		return nil, fmt.Errorf("anthropic: marshal request: %w", marshalErr)
	}

	// Circuit breaker pre-check: same gate the deleted adapter applied.
	if c.CircuitBreaker != nil && c.CircuitBreaker.IsOpen() {
		return nil, errors.New("circuit breaker open: provider rate limited after multiple retries")
	}

	// Rate-limit pre-flight + pacing. Cache hints are sourced per call via
	// effectiveCacheHints(in) so concurrent requests on the same Client
	// don't race on the deprecated shared c.cacheHints field
	// (FU-13 / CW-20260520-0054).
	if c.RateTracker != nil {
		estimatedTokens := len(payload) / 4
		cacheableBytes := 0
		hints := c.effectiveCacheHints(in)
		if len(hints) > 0 {
			cacheableBytes = computeCacheablePrefixBytes(payload, hints)
			estimatedTokens -= cacheableBytes / 4
			if estimatedTokens < 0 {
				estimatedTokens = 0
			}
		}
		avail, limit := c.RateTracker.Remaining()
		slog.Debug("provider: rate budget preflight",
			"provider", "anthropic",
			"estimated_tokens", estimatedTokens,
			"cacheable_bytes", cacheableBytes,
			"payload_bytes", len(payload),
			"available_tpm", avail,
		)
		// If the request alone is larger than the per-minute window, no
		// amount of waiting can fit it — signal the caller to compact
		// instead of repeating waits until the outer ctx deadline fires.
		if limit > 0 && estimatedTokens > limit {
			slog.Warn("provider: request exceeds per-minute rate budget — signaling caller to compact",
				"provider", "anthropic",
				"estimated_tokens", estimatedTokens,
				"limit", limit,
			)
			return nil, fmt.Errorf("%w: estimated %d tokens vs %d limit",
				llmcontracts.ErrRequestExceedsRateBudget, estimatedTokens, limit)
		}
		if wait := c.RateTracker.WaitTime(estimatedTokens); wait > 0 {
			slog.Info("provider: pacing — waiting for rate-limit budget",
				"provider", "anthropic",
				"wait", wait,
				"estimated_tokens", estimatedTokens,
				"available_tpm", avail,
				"limit_tpm", limit,
			)
			if werr := llmcontracts.PacingWait(ctx, wait, c.OnStatus); werr != nil {
				return nil, fmt.Errorf("anthropic: ctx canceled during rate-limit wait: %w", werr)
			}
		}
	}

	// Per-call options: anthropic-beta header (prompt caching baseline +
	// optional interleaved thinking).
	opts := c.requestOptions(ctx, interleavedThinking)

	stream := api.Messages.NewStreaming(ctx, params, opts...)
	if streamErr := stream.Err(); streamErr != nil {
		// NewStreaming surfaces non-OK setup errors via Err() (e.g. auth).
		return nil, translateError(streamErr)
	}

	ch := make(chan llmtypes.StreamEvent, 64)
	failure.Guard(c.panics).Go("anthropic stream", func() { c.runStream(ctx, stream, ch, interleavedThinking || effort != "") }, nil)
	return ch, nil
}

// runStream consumes the SDK event stream and emits internal StreamEvents.
// Tracks tool_use accumulators (id/name + partial JSON deltas) and thinking
// accumulators for interleaved thinking. Records input tokens to the rate
// tracker on message_start usage events so the sliding window stays
// accurate across turns.
func (c *Client) runStream(ctx context.Context, stream *ssestream.Stream[sdk.MessageStreamEventUnion], ch chan<- llmtypes.StreamEvent, interleavedThinking bool) {
	defer close(ch)
	defer failure.RecoverStream(ctx, c.panics, "anthropic stream", ch)
	defer func() {
		// Close errors here are best-effort: the stream is already drained
		// (or aborted), and surfacing a close error would obscure the real
		// stream error already emitted.
		_ = stream.Close()
	}()

	type toolUseAcc struct {
		id    string
		name  string
		input strings.Builder
	}
	type thinkingAcc struct {
		text      strings.Builder
		signature string
	}

	var lastOutputTokens int
	var currentTool *toolUseAcc
	var currentThinking *thinkingAcc

	busy := keepalive.Start(ctx)
	emit := func(event llmtypes.StreamEvent) bool {
		select {
		case ch <- event:
			busy.Sent()
			return true
		case <-ctx.Done():
			return false
		}
	}
	for stream.Next() {
		select {
		case <-ctx.Done():
			if !emit(llmtypes.StreamEvent{Type: llmtypes.EventError, Error: "context canceled"}) {
				return
			}
			return
		default:
		}

		ev := stream.Current()
		// A frame arrived; if nothing was passed on for a while (the model
		// is writing a tool input or thinking), say the stream is busy.
		if busy.Due() && !emit(llmtypes.StreamEvent{Type: keepalive.Event}) {
			return
		}
		switch ev.Type {
		case "message_start":
			// Usage on message_start carries input_tokens (and cache
			// creation/read counts). Record input to the rate tracker for
			// sliding-window math and emit a normalized usage event.
			start := ev.AsMessageStart()
			u := start.Message.Usage
			// message_start output is provisional; only message_delta reports billed output.
			if c.RateTracker != nil && u.InputTokens > 0 {
				c.RateTracker.Record(int(u.InputTokens))
			}
			if !emit(llmtypes.StreamEvent{
				Type: llmtypes.EventUsage,
				Usage: &llmtypes.Usage{
					InputTokens:         int(u.InputTokens),
					CacheCreationTokens: int(u.CacheCreationInputTokens),
					CacheReadTokens:     int(u.CacheReadInputTokens),
				},
			}) {
				return
			}
			if u.CacheCreationInputTokens > 0 || u.CacheReadInputTokens > 0 {
				slog.Debug("provider: prompt cache",
					"provider", "anthropic",
					"creation", u.CacheCreationInputTokens,
					"read", u.CacheReadInputTokens,
					"input", u.InputTokens,
				)
			}

		case "content_block_start":
			cbs := ev.AsContentBlockStart()
			switch cbs.ContentBlock.Type {
			case "tool_use":
				currentTool = &toolUseAcc{
					id:   cbs.ContentBlock.ID,
					name: cbs.ContentBlock.Name,
				}
				currentThinking = nil
			case "thinking":
				if interleavedThinking {
					currentThinking = &thinkingAcc{
						signature: cbs.ContentBlock.Signature,
					}
				}
				currentTool = nil
			default:
				currentTool = nil
				currentThinking = nil
			}

		case "content_block_delta":
			cbd := ev.AsContentBlockDelta()
			switch cbd.Delta.Type {
			case "text_delta":
				if !emit(llmtypes.StreamEvent{
					Type:    llmtypes.EventDelta,
					Content: cbd.Delta.Text,
				}) {
					return
				}
			case "input_json_delta":
				if currentTool != nil {
					currentTool.input.WriteString(cbd.Delta.PartialJSON)
				}
			case "thinking_delta":
				if interleavedThinking && currentThinking != nil {
					currentThinking.text.WriteString(cbd.Delta.Thinking)
				}
			case "signature_delta":
				if interleavedThinking && currentThinking != nil {
					currentThinking.signature += cbd.Delta.Signature
				}
			}

		case "content_block_stop":
			if currentTool != nil {
				tu := currentTool
				// AD-19: keep Anthropic and OpenAI aligned on graceful
				// degradation for malformed streamed tool arguments.
				input := toolargs.ParseObject(tu.input.String())
				if !emit(llmtypes.StreamEvent{
					Type: llmtypes.EventToolUse,
					ToolUse: &llmtypes.ToolUseBlock{
						ID:    tu.id,
						Name:  tu.name,
						Input: input,
					},
				}) {
					return
				}
				currentTool = nil
			}
			if interleavedThinking && currentThinking != nil {
				if !emit(llmtypes.StreamEvent{
					Type: llmtypes.EventThinking,
					ThinkingBlock: &llmtypes.ThinkingBlock{
						Thinking:  currentThinking.text.String(),
						Signature: currentThinking.signature,
					},
				}) {
					return
				}
				currentThinking = nil
			}

		case "message_delta":
			md := ev.AsMessageDelta()
			outputDelta := int(md.Usage.OutputTokens) - lastOutputTokens
			lastOutputTokens = int(md.Usage.OutputTokens)
			if !emit(llmtypes.StreamEvent{
				Type: llmtypes.EventUsage,
				Usage: &llmtypes.Usage{
					OutputTokens: outputDelta,
					StopReason:   string(md.Delta.StopReason),
				},
			}) {
				return
			}

		case "message_stop":
			if !emit(llmtypes.StreamEvent{Type: llmtypes.EventDone}) {
				return
			}
		}
	}

	if streamErr := stream.Err(); streamErr != nil {
		// Non-terminal error from the SDK (network drop, decode failure,
		// API error mid-stream). Translate to internal error event so the
		// chat loop's error envelope path picks it up.
		if !emit(failure.Event(translateError(streamErr))) {
			return
		}
	}
}
