package anthropic

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/hollis-labs/nanite/internal/provider/sampling"
	"github.com/hollis-labs/nanite/internal/provider/toolchoice"
	"maps"
	"slices"
	"strings"

	sdk "github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
	llmcontracts "github.com/hollis-labs/libs/llm/core/llmcontracts"
	llmtypes "github.com/hollis-labs/libs/llm/core/llmtypes"
)

// openAIReasoningSignaturePrefix is openai.ReasoningSignaturePrefix, kept
// here so this adapter does not import the other; a test pins them equal.
const openAIReasoningSignaturePrefix = "openai-chat-reasoning;"

// buildSystemBlocks renders the system portion of a request as []TextBlockParam.
// When the request carries SlotBlocks, each block becomes its own block. The
// SystemPrompt block carries cache_control when plan.System is true. Slot
// blocks whose names appear in plan.SlotMarkers also carry cache_control —
// the marker priority is codified in cache_plan.go (CW-20260512-0109, W3):
// the stable cacheable prefix is defined exhaustively by
// stablePrefixSlotPriority (today [SlotUniversal, SlotSystem]). The
// planner walks SlotBlocks while the slot name is in that priority list
// and stops at the first slot not in the list; there is no contiguous-walk
// past the priority list. Per-turn dynamic slots (workspace context,
// broker selections) and slots not listed in stablePrefixSlotPriority are
// never marked.
// When there are no slots, falls back to a single block off SystemPrompt.
//
// Marker emission is gated by the per-request cachePlan rather than by
// hint inspection directly, so Anthropic's 4-marker cap is enforced
// centrally — see cache_plan.go.
func (c *Client) buildSystemBlocks(in llmtypes.ChatRequest, plan cachePlan) []sdk.TextBlockParam {
	if len(in.SlotBlocks) == 0 {
		if in.SystemPrompt == "" {
			return nil
		}
		block := sdk.TextBlockParam{Text: in.SystemPrompt}
		if plan.System {
			block.CacheControl = cacheControl(plan.SystemTTL)
		}
		return []sdk.TextBlockParam{block}
	}
	// Build a set of slot names to mark for O(1) lookup during the walk.
	// Order doesn't matter for placement — each slot block carries its own
	// name and the marker decision is per-slot.
	markedSlotNames := make(map[string]bool, len(plan.SlotMarkers))
	for _, name := range plan.SlotMarkers {
		markedSlotNames[name] = true
	}
	out := make([]sdk.TextBlockParam, 0, len(in.SlotBlocks)+1)
	if in.SystemPrompt != "" {
		block := sdk.TextBlockParam{Text: in.SystemPrompt}
		// Mark the prefix ONLY when no slot marker will be planted, because
		// that is exactly what planCacheMarkersWithHints budgeted for:
		// staticCount is len(plan.SlotMarkers), falling back to 1 when that
		// is empty. Marking here as well as on the slots spends a marker the
		// planner never counted, and the request is rejected outright once
		// the total reaches five — "A maximum of 4 blocks with cache_control
		// may be provided. Found 5" (CW, 2026-09-16, surfaced the first time
		// a reflex reminder added a slot to an agent already carrying tools
		// and a recent-message marker).
		//
		// Dropping the marker costs nothing here: with SlotBlocks present
		// this block is extraSystemPrefix, the dynamic per-turn prefix, and
		// the stable content lives in the slots. Caching a string that
		// changes every turn buys no hit and invalidates the offset.
		if plan.System && len(plan.SlotMarkers) == 0 {
			block.CacheControl = cacheControl(plan.SystemTTL)
		}
		out = append(out, block)
	}
	for _, s := range in.SlotBlocks {
		if s.Content == "" {
			continue
		}
		block := sdk.TextBlockParam{Text: s.Content}
		if markedSlotNames[s.Name] {
			block.CacheControl = cacheControl(plan.SystemTTL)
		}
		out = append(out, block)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// buildTools converts internal tool definitions into the SDK's
// []ToolUnionParam shape, applying cache_control on the last entry when
// plan.Tools is true. Strict pass-through preserves the CW-20260420-0007
// default-non-strict contract — the wrapper only sets Strict=true when
// ToolDefinition.Strict explicitly points to true.
func (c *Client) buildTools(tools []llmtypes.ToolDefinition, plan cachePlan) []sdk.ToolUnionParam {
	if len(tools) == 0 {
		return nil
	}
	shouldCache := plan.Tools
	out := make([]sdk.ToolUnionParam, len(tools))
	for i, t := range tools {
		toolParam := sdk.ToolParam{
			Name:        t.Name,
			InputSchema: buildInputSchema(t.InputSchema),
		}
		if t.Description != "" {
			toolParam.Description = sdk.String(t.Description)
		}
		if t.Strict != nil && *t.Strict {
			toolParam.Strict = sdk.Bool(true)
		}
		if shouldCache && i == len(tools)-1 {
			toolParam.CacheControl = cacheControl(plan.ToolsTTL)
		}
		out[i] = sdk.ToolUnionParam{OfTool: &toolParam}
	}
	return out
}

// buildMessages translates internal ChatMessages into MessageParam[]. The
// last plan.RecentMessages trailing user messages get cache_control on their
// last non-thinking content block. plan.RecentMessages is the
// budget-enforced count (may be less than the raw "recent_message" hint
// count when the per-request 4-marker cap kicks in — see cache_plan.go).
func (c *Client) buildMessages(messages []llmtypes.ChatMessage, plan cachePlan) []sdk.MessageParam {
	cacheCount := plan.RecentMessages

	// Identify the indices of the trailing user messages (last N user messages
	// where N=cacheCount). Walk backwards counting user messages.
	cacheableUserIdx := map[int]int{}
	if cacheCount > 0 {
		seen := 0
		for i := len(messages) - 1; i >= 0 && seen < cacheCount; i-- {
			if messages[i].Role == "user" {
				cacheableUserIdx[i] = seen
				seen++
			}
		}
	}

	out := make([]sdk.MessageParam, 0, len(messages))
	for i, m := range messages {
		var role sdk.MessageParamRole
		switch m.Role {
		case "assistant":
			role = sdk.MessageParamRoleAssistant
		default:
			// "user" plus any unknown role falls through as user — matches
			// the lenient shape the deleted adapter accepted (it never
			// errored on role).
			role = sdk.MessageParamRoleUser
		}

		recentIndex, applyCache := cacheableUserIdx[i]
		blocks := contentBlocksFromMessage(m, applyCache, plan.RecentTTLs[recentIndex])
		if len(blocks) == 0 {
			// Anthropic requires every message to carry content and rejects
			// the whole request otherwise — 400 "messages.N.content: Field
			// required". A message with nothing in it conveys nothing to the
			// model either, so dropping it loses no information the request
			// could have carried.
			//
			// This is reachable in normal use: an assistant turn whose entire
			// reply was a ```nanite-envelope fence has that fence lifted out
			// for rendering, leaving empty text and no content blocks. The
			// turn looks fine on screen — a card is exactly what was wanted —
			// and then poisons the NEXT request, so the failure surfaces one
			// turn after the message that caused it (CW, 2026-09-16).
			//
			// Only fully empty messages are dropped, so a tool_use block can
			// never be orphaned from the tool_result that answers it.
			continue
		}
		out = append(out, sdk.MessageParam{Role: role, Content: blocks})
	}
	return out
}

// contentBlocksFromMessage flattens a ChatMessage into ContentBlockParamUnion[].
// Blocks ordering is preserved. When applyCache is true, cache_control is set
// on the last non-thinking block — Anthropic rejects cache_control on
// thinking blocks. When the message has no ContentBlocks, falls back to a
// single text block from m.Content.
func contentBlocksFromMessage(m llmtypes.ChatMessage, applyCache bool, ttl string) []sdk.ContentBlockParamUnion {
	if len(m.ContentBlocks) == 0 {
		if m.Content == "" {
			return nil
		}
		text := sdk.TextBlockParam{Text: m.Content}
		if applyCache {
			text.CacheControl = cacheControl(ttl)
		}
		return []sdk.ContentBlockParamUnion{{OfText: &text}}
	}

	out := make([]sdk.ContentBlockParamUnion, 0, len(m.ContentBlocks))
	// Find last non-thinking block index for cache_control placement.
	lastNonThinking := -1
	if applyCache {
		for i := len(m.ContentBlocks) - 1; i >= 0; i-- {
			if m.ContentBlocks[i].Type != "thinking" {
				lastNonThinking = i
				break
			}
		}
	}

	for i, b := range m.ContentBlocks {
		switch b.Type {
		case "text":
			text := sdk.TextBlockParam{Text: b.Text}
			if applyCache && i == lastNonThinking {
				text.CacheControl = cacheControl(ttl)
			}
			out = append(out, sdk.ContentBlockParamUnion{OfText: &text})
		case "tool_use":
			var input any
			if b.Input != nil {
				input = *b.Input
			} else {
				input = map[string]any{}
			}
			tu := sdk.ToolUseBlockParam{
				ID:    b.ID,
				Name:  b.Name,
				Input: input,
			}
			if applyCache && i == lastNonThinking {
				tu.CacheControl = cacheControl(ttl)
			}
			out = append(out, sdk.ContentBlockParamUnion{OfToolUse: &tu})
		case "tool_result":
			tr := sdk.ToolResultBlockParam{
				ToolUseID: b.ToolUseID,
				Content: []sdk.ToolResultBlockParamContentUnion{
					{OfText: &sdk.TextBlockParam{Text: b.Content}},
				},
			}
			if b.IsError {
				tr.IsError = sdk.Bool(true)
			}
			if applyCache && i == lastNonThinking {
				tr.CacheControl = cacheControl(ttl)
			}
			out = append(out, sdk.ContentBlockParamUnion{OfToolResult: &tr})
		case "thinking":
			// Anthropic requires both thinking text and signature; without
			// signature the block is invalid and rejected. Mirror the
			// deleted adapter's tolerance: emit when both are present.
			if b.Text == "" || b.Signature == "" {
				continue
			}
			// Reasoning read from an OpenAI-compatible Chat Completions
			// stream carries a marker, not an Anthropic signature
			// (openai.ReasoningSignaturePrefix); Anthropic would reject it.
			if strings.HasPrefix(b.Signature, openAIReasoningSignaturePrefix) {
				continue
			}
			out = append(out, sdk.ContentBlockParamUnion{
				OfThinking: &sdk.ThinkingBlockParam{
					Thinking:  b.Text,
					Signature: b.Signature,
				},
			})
		}
	}
	return out
}

// buildMessageParams constructs the SDK MessageNewParams for a ChatRequest,
// applying cache_control + thinking_config when configured. Used by both
// the streaming and non-streaming paths so request shape stays consistent.
//
// Cache hints come from effectiveCacheHints(in): per-call in.CacheHints
// wins, falling back to the deprecated c.cacheHints only when the caller
// has not migrated. This keeps concurrent requests on a shared Client
// from racing on the singleton field (FU-13 / CW-20260520-0054).
func (c *Client) buildMessageParams(in llmtypes.ChatRequest, model string, interleavedThinking bool, reasoningCfg llmcontracts.ReasoningConfig) sdk.MessageNewParams {
	plan := planCacheMarkersWithHints(in, c.effectiveCacheHints(in))
	params := sdk.MessageNewParams{
		Model:     model,
		MaxTokens: c.resolveMaxTokens(in),
		Messages:  c.buildMessages(in.Messages, plan),
	}
	if sys := c.buildSystemBlocks(in, plan); len(sys) > 0 {
		params.System = sys
	}
	if tools := c.buildTools(in.Tools, plan); len(tools) > 0 {
		params.Tools = tools
	}
	if interleavedThinking && reasoningCfg.BudgetTokens > 0 {
		params.Thinking = sdk.ThinkingConfigParamOfEnabled(int64(reasoningCfg.BudgetTokens))
	}
	return params
}

// buildInputSchema carries a tool's JSON-schema document into
// ToolInputSchemaParam. Properties and required go to their typed fields;
// other keywords ($defs, additionalProperties, description and so on) go
// through ExtraFields so the tool's schema is not reduced to a bare object.
// "type" is always "object", which is all the Messages API accepts.
//
// The API also refuses anyOf, oneOf and allOf at the top level, so those are
// not forwarded. Their branches' properties are folded into properties
// (declared names win, then allOf, anyOf, oneOf in branch order), which keeps
// the fields visible to the model. Only allOf's required names stay required;
// the tool still validates its own input.
func buildInputSchema(schema map[string]any) sdk.ToolInputSchemaParam {
	param := sdk.ToolInputSchemaParam{
		Properties: extractSchemaProperties(schema),
		Required:   extractSchemaRequired(schema),
	}
	for k, v := range schema {
		switch k {
		case "type", "properties", "required", "anyOf", "oneOf", "allOf":
			continue
		}
		if param.ExtraFields == nil {
			param.ExtraFields = make(map[string]any, len(schema))
		}
		param.ExtraFields[k] = v
	}
	// A fixed order keeps the tool block byte-stable for the prompt cache.
	for _, k := range []string{"allOf", "anyOf", "oneOf"} {
		if v, ok := schema[k]; ok {
			param.Properties = foldBranchProperties(param.Properties, v)
		}
	}
	// Every allOf branch must hold, so its required names stay required.
	if list, ok := schema["allOf"].([]any); ok {
		for _, b := range list {
			branch, _ := b.(map[string]any)
			for _, name := range extractSchemaRequired(branch) {
				if !slices.Contains(param.Required, name) {
					param.Required = append(param.Required, name)
				}
			}
		}
	}
	return param
}

// foldBranchProperties adds each property named by a combinator's branches
// to props when props is a map that does not define it already.
func foldBranchProperties(props any, branches any) any {
	merged, ok := props.(map[string]any)
	if !ok {
		return props
	}
	list, _ := branches.([]any)
	for _, b := range list {
		branch, _ := b.(map[string]any)
		bp, _ := branch["properties"].(map[string]any)
		for name, def := range bp {
			if _, exists := merged[name]; !exists {
				merged[name] = def
			}
		}
	}
	return merged
}

// extractSchemaProperties returns a copy of the "properties" map of a
// JSON-schema document. A schema without one (a no-argument tool, or one
// built from anyOf/$ref) gets an empty object, so the request always carries
// "properties" rather than a bare {"type":"object"}.
func extractSchemaProperties(schema map[string]any) any {
	p, ok := schema["properties"]
	if !ok || p == nil {
		return map[string]any{}
	}
	if m, ok := p.(map[string]any); ok {
		return maps.Clone(m)
	}
	return p
}

// extractSchemaRequired pulls the "required" array out of a JSON-schema
// document, normalising to []string when present.
func extractSchemaRequired(schema map[string]any) []string {
	if schema == nil {
		return nil
	}
	raw, ok := schema["required"]
	if !ok {
		return nil
	}
	switch v := raw.(type) {
	case []string:
		return slices.Clone(v)
	case []any:
		out := make([]string, 0, len(v))
		for _, x := range v {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// EstimateCacheablePrefix implements llmcontracts.Cacheable. Builds the same
// MessageNewParams the wrapper would send, marshals it, and returns the
// offset of the last cache_control marker / 4 (token approximation).
//
// Hints are sourced via effectiveCacheHints(in) — per-call in.CacheHints
// takes precedence over the deprecated c.cacheHints. Future readers
// changing the heuristic should keep this in lock-step with the
// rate-budget pre-flight in StreamChat; both must consume the same
// payload bytes and same hint source.
func (c *Client) EstimateCacheablePrefix(ctx context.Context, in llmtypes.ChatRequest) int {
	hints := c.effectiveCacheHints(in)
	if len(hints) == 0 {
		return 0
	}
	model, err := resolveModel(in)
	if err != nil {
		// EstimateCacheablePrefix is a heuristic — caller can't surface
		// an error, so an unresolvable model just yields 0 (no cached
		// prefix estimate). The real StreamChat / Complete call will
		// surface ErrModelRequired loudly.
		return 0
	}
	reasoningCfg := llmcontracts.ReasoningConfigFromContext(ctx)
	interleavedThinking := shouldEnableInterleavedThinking(reasoningCfg, model)
	params := c.buildMessageParams(in, model, interleavedThinking, reasoningCfg)
	payload, err := json.Marshal(params)
	if err != nil {
		return 0
	}
	return computeCacheablePrefixBytes(payload, hints) / 4
}

// computeCacheablePrefixBytes approximates the byte size of the cached
// prefix in payload as the offset of the last `"cache_control":{` marker.
// rev abb3a08 for the prose justification.
func computeCacheablePrefixBytes(payload []byte, hints []llmcontracts.CacheHint) int {
	if len(hints) == 0 {
		return 0
	}
	idx := bytes.LastIndex(payload, []byte(`"cache_control":{`))
	if idx < 0 {
		return 0
	}
	return idx
}

// betaHeaderRequestOption returns a per-call option setting the
// `anthropic-beta` header. Combines the baseline prompt-caching beta with
// optional interleaved-thinking when applicable.
func betaHeaderRequestOption(interleavedThinking bool) option.RequestOption {
	value := "prompt-caching-2024-07-31"
	if interleavedThinking {
		value += "," + InterleavedThinkingBetaHeader
	}
	return option.WithHeader("anthropic-beta", value)
}

// cacheControl keeps the old wire bytes when no TTL is requested.
func cacheControl(ttl string) sdk.CacheControlEphemeralParam {
	marker := sdk.NewCacheControlEphemeralParam()
	if ttl != "" {
		marker.TTL = sdk.CacheControlEphemeralTTL(ttl)
	}
	return marker
}

func (c *Client) buildRequestParams(ctx context.Context, in llmtypes.ChatRequest, model string, thinking bool, reasoning llmcontracts.ReasoningConfig) sdk.MessageNewParams {
	params := c.buildMessageParams(in, model, thinking, reasoning)
	if t := sampling.From(ctx).Temperature; t != nil && *t <= 1 && !thinking && supportsTemperature(model) {
		params.Temperature = sdk.Float(*t)
	}
	applyEffort(&params, adaptiveEffort(ctx, model))
	if toolchoice.IsNone(ctx) {
		none := sdk.NewToolChoiceNoneParam()
		params.ToolChoice = sdk.ToolChoiceUnionParam{OfNone: &none}
	}
	return params
}

// Claude 4.7 and later reject sampling controls even without thinking.
// Prefer omission on unrecognized aliases.
func supportsTemperature(model string) bool {
	if strings.HasPrefix(model, "claude-3-") {
		return true
	}
	for _, family := range []string{"claude-sonnet-4", "claude-opus-4", "claude-haiku-4"} {
		if model == family {
			return true
		}
		if tail, ok := strings.CutPrefix(model, family+"-"); ok {
			minor, _, _ := strings.Cut(tail, "-")
			return allDigits(minor) && (len(minor) == 8 || (len(minor) == 1 && minor <= "6"))
		}
	}
	return false
}
