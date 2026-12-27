package events

import (
	"encoding/json"
	"time"

	"github.com/hollis-labs/libs/agent/steer"
	"github.com/hollis-labs/libs/harness/core/adapters/runtimeevents"
	"github.com/hollis-labs/libs/llm/core/llmtypes"
	"github.com/hollis-labs/nanite/internal/permission"
	"github.com/hollis-labs/nanite/internal/slots"
	"github.com/hollis-labs/nanite/internal/tools"
)

type Sink = runtimeevents.Sink

// Answer contains a host's answer to a question.
type Answer struct{ Value json.RawMessage }

// Event is an event emitted by a run.
type Event interface {
	event()
	metadata() EventMeta
}

// EventMeta identifies and orders events within a run.
type EventMeta struct {
	DecisionID string `json:",omitempty"`
	RunID      string
	Seq        uint64
}

func (EventMeta) event()                {}
func (m EventMeta) metadata() EventMeta { return m }

// Result is the final output of a turn.
type Result struct {
	Text, StopReason string
	Usage            Usage
	Steps            int
	// Dispatched holds a host dispatch's outcomes, one per start in the
	// order given; it is empty for a model turn.
	Dispatched []Dispatched
}

// Dispatched is the outcome of one subtask a host started with Dispatch.
// Result is the JSON the model would get from the subtask tool: a foreground
// subtask's result contract, or a background subtask's job handle. Err is set
// instead when the subtask could not start (an unknown variant, the budget
// spent, a cancelled wait). IsError marks a result whose status is not ok.
type Dispatched struct {
	Result  json.RawMessage
	IsError bool
	Err     string
}

// RunStarted marks the beginning of a run.
type RunStarted struct{ EventMeta }

// SlotsAssembled contains the slot assembly report.
type SlotsAssembled struct {
	EventMeta
	Report slots.Report
	// BasePrompt is the base prompt the turn's Universal slot carried.
	BasePrompt BasePrompt
}

// BasePrompt says which base prompt a turn used, so a trace or an eval can
// attribute results to it without carrying the text.
type BasePrompt struct {
	// Source is "builtin", the host's label for a replacement, or
	// "replaced" when it gave none.
	Source string `json:"source"`
	// Digest is the first 12 hex digits of the text's SHA-256; the empty
	// text (no base prompt) has one too.
	Digest string `json:"digest"`
	// Tokens is the text's estimated size; zero for no base prompt.
	Tokens int `json:"tokens"`
}

// TextDelta contains newly generated assistant text.
type TextDelta struct {
	EventMeta
	Text string
}

// InputInjected reports input the host added to the running turn
// (Run.Inject): the turn stored it as a user message, which the next model
// request carries. Text is that message's text, scrubbed.
type InputInjected struct {
	EventMeta
	MessageID string
	Text      string
}

// SkillSkipped reports a skill of a global or host skills directory that
// could not be loaded: the turn runs without it. File is its SKILL.md (or
// the directory), Reason why.
type SkillSkipped struct {
	EventMeta
	File, Reason string
}

// Thinking contains newly generated reasoning text.
type Thinking struct {
	EventMeta
	Text string
}

// ToolCallStarted describes a requested tool call.
type ToolCallStarted struct {
	EventMeta
	CallID, Name string
	Input        json.RawMessage
}

// PermissionAsked records a tool call requiring human approval.
type PermissionAsked struct {
	EventMeta
	Request permission.PermissionRequest
}

// PermissionResolved reports the tool permission decision.
type PermissionResolved struct {
	EventMeta
	ID       string
	Decision permission.PermissionDecision
}

// ToolCallFinished reports the outcome of a tool call.
type ToolCallFinished struct {
	EventMeta
	CallID   string
	Result   tools.Result
	IsError  bool
	Duration time.Duration
}

// Question requests a typed answer from the host.
type Question struct {
	EventMeta
	ID, Prompt string
	Schema     json.RawMessage
	// Subtask names the subtask that asked, when a child's question (an MCP
	// elicitation) was relayed to this root conversation; nil otherwise.
	Subtask *permission.SubtaskOrigin
}

// SubagentStarted reports the launch of a subtask's child conversation.
type SubagentStarted struct {
	EventMeta
	// ParentID is the conversation that started it; Depth is 1 for a root's
	// child and 2 under a lead.
	ID, ParentID, Variant, Goal string
	Depth                       int
	Background                  bool
}

// SubagentFinished reports the outcome of a foreground subtask. Status is
// ok, partial, limit, error, cancelled or denied. Limit is the child's stop reason
// when it stopped at a step, token, time or context limit before finishing;
// the child did not fail, but its work is incomplete.
type SubagentFinished struct {
	EventMeta
	// ParentID and Depth are as in SubagentStarted.
	ID, ParentID, Variant string
	Depth                 int
	Status                string
	Result                Result
	Err                   error
	Limit                 string
}

// SubtaskProgress reports where a running subtask is: its step, the tool it
// is calling and a short status line. It is rate-limited per subtask and is
// for the host only; the parent model never sees it. A depth-2 subtask's
// progress, start and finish all reach the root's run.
type SubtaskProgress struct {
	EventMeta
	// ID is the subtask's conversation; ParentID the conversation that
	// started it, and Depth how far below the root it runs (1 for a root's
	// child, 2 under a lead).
	ID, ParentID, Variant string
	Depth                 int
	// Step is the step the subtask is in; Tool the tool it is calling, if
	// any; StatusLine a short summary.
	Step       int
	Tool       string
	StatusLine string
	// Background marks a background subtask, whose progress lands in
	// whatever turn its parent conversation is running. Its last progress
	// event carries Status, how it ended; Status is empty while it runs. A
	// foreground subtask that waited for a slot and never started also gets
	// a last event with Status cancelled, refused or error.
	Background bool
	Status     string
}

// Steered reports what steering decided for a root turn, before the model
// runs: the mode in force and where it came from, the active work slots, the
// reflexes that fired, classifier suggestions the owner may accept (they are
// never applied on their own) and reflex actions the host carries out.
// Halted means a reflex answered the message and the model was not called.
//
// A Steered with Event set reports reflexes a host event fired during the
// turn (Nanite's own TopicCompacted): only Fired and Actions are set.
type Steered struct {
	EventMeta
	Event            string
	Mode, ModeSource string
	Slots            []string
	Why              string
	Fired            []string
	Halted           bool
	Suggestions      []steer.Verdict
	Actions          []steer.Action
}

// NoticePosted reports a notice posted to a conversation: a background job's
// completion, a relayed ask waiting for a turn, or a host's own PostNotice.
// It is reported on the conversation's running turn, if any, and to every
// notice subscriber. RunID in EventMeta is the turn it was reported on, or
// empty when the conversation had none; the notice itself waits in the store
// for the next turn either way.
type NoticePosted struct {
	EventMeta
	ID, ConversationID, Kind, Body string
	// Chained marks a notice caused by work a notice turn started (a
	// background subtask or job it began, or an ask one of those relayed).
	// A host should not start another notice turn for it, so notice turns
	// cannot keep themselves going.
	Chained bool
	// Dropped, on a subscriber's channel, counts the notices this subscriber
	// lost just before this one because its queue was full (see
	// NoticeQueueLimit); it is 0 on a run's event.
	Dropped int
}

// LimitReason returns stop when it reports that a turn stopped at a step,
// token or context limit, and "" for a finished turn.
func LimitReason(stop string) string {
	switch stop {
	case StopMaxSteps, StopStepCeiling, StopTokenBudget, StopWallBudget, llmtypes.StopReasonMaxTokens, StopContextWindowExceeded:
		return stop
	}
	return ""
}

const (
	// StopMaxSteps is the stop reason of a turn that reached the step limit
	// it was given (runtime.max_steps, Options.MaxSteps or a variant's
	// budgets.steps).
	StopMaxSteps = "max_steps"
	// StopStepCeiling is the stop reason of a turn with no step limit that
	// reached the engine's runaway ceiling (engine.StepCeiling steps).
	StopStepCeiling = "step_ceiling"
	// StopTokenBudget is the stop reason of a subtask that spent its
	// variant's token budget, or of a turn or subtask that reached the token
	// budget a root turn shares with its subtasks.
	StopTokenBudget = "token_budget"
	// StopWallBudget is the stop reason of a subtask that ran past its
	// variant's wall-clock budget.
	StopWallBudget = "wall_time"
	// StopContextWindowExceeded is the provider stop reason for a response
	// cut off because the context window is full.
	StopContextWindowExceeded = "model_context_window_exceeded"
)

// CompactionStarted reports that the conversation history is about to be
// compacted. Exactly one Compacted or CompactionFailed follows it.
type CompactionStarted struct {
	EventMeta
	// Before is the conversation's estimated size in tokens; RequestBefore
	// the whole request's (fixed slots, tool schemas and conversation),
	// calibrated by what the provider counted for the last request.
	Before, RequestBefore int
}

// CompactionFailed reports that compaction did not complete. The history is
// unchanged.
type CompactionFailed struct {
	EventMeta
	Err error
}

// Compacted reports the change in token usage after context compaction.
type Compacted struct {
	EventMeta
	// Before and After are the conversation's estimated size in tokens;
	// RequestBefore and RequestAfter the whole request's, calibrated as in
	// CompactionStarted.
	Before, After, RequestBefore, RequestAfter int
}

// Usage reports model token use.
type Usage struct {
	EventMeta
	InputTokens, OutputTokens, CacheReadTokens, CacheWriteTokens int
	// Subtask is set when this is a finished subtask's usage: the child
	// conversation's id.
	Subtask string
	// Background marks a background subtask's usage, reported on whatever
	// parent turn is running when the subtask finishes. It is not part of
	// that turn's total: summing a turn's Usage events without Background
	// gives the turn's total, foreground subtasks included.
	Background bool
}

// RunFinished marks successful termination.
type RunFinished struct {
	EventMeta
	Result Result
}

// RunFailed marks unsuccessful termination.
type RunFailed struct {
	EventMeta
	Err error
}

// AutoApproved reports an approval prompt skipped in host-enabled testing mode.
// InputSummary contains no input values.
type AutoApproved struct {
	EventMeta
	Conversation, CallID, Tool, InputSummary string
}

// IntegrityChecked reports a conversation integrity check that recovery or
// Resume ran. It carries no content: the stage that ran it, the disposition,
// the worst severity, and how many findings had each code.
type IntegrityChecked struct {
	EventMeta
	Conversation string
	Stage        string // "recover" or "resume"
	Disposition  string // "resumable" or "blocked"
	Severity     string // worst finding severity; "info" when clean
	Codes        map[string]int
}

// BudgetWarning reports the first crossing of 80% of a UTC-day token cap.
type BudgetWarning struct {
	EventMeta
	Day           string
	Tokens, Limit int64
}

// ToolDenied records a per-turn tool boundary denial before authorization.
type ToolDenied struct {
	EventMeta
	CallID, Name, PolicyID, Revision, Enforcement string
}
