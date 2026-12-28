package zcode

import "encoding/json"

// Event type discriminators (subset).
const (
	EventSessionCreated = "session.created"
	EventTurnStarted    = "turn.started"
	EventPartDelta      = "part.delta"
	EventModelStreaming = "model.streaming"
	EventToolUpdated    = "tool.updated"
	EventTurnCompleted  = "turn.completed"
	EventTurnFailed     = "turn.failed"
	EventMessageUpsert  = "message.upserted"
)

// SessionEvent is the payload of a "session/event" notification. It is a
// discriminated union on Type; Payload carries the event-specific body.
type SessionEvent struct {
	SessionID    string          `json:"sessionId"`
	EventID      string          `json:"eventId,omitempty"`
	TurnID       string          `json:"turnId,omitempty"`
	Type         string          `json:"type"`
	Seq          int64           `json:"seq"`
	DeliveryKind string          `json:"deliveryKind,omitempty"`
	Payload      json.RawMessage `json:"payload"`
}

// PartDeltaPayload is the payload of a "part.delta" event. Text content is
// carried when Field == "text"; reasoning/input/output fields are also possible.
type PartDeltaPayload struct {
	MessageID string `json:"messageId"`
	PartID    string `json:"partId"`
	Field     string `json:"field"` // text | reasoning | input | output
	Delta     string `json:"delta"`
}

// ModelStreamingPayload is the payload of a "model.streaming" event. Kind is one
// of start | finish | error | text_start | text_delta | text_end |
// reasoning_start | reasoning_delta | reasoning_end | tool_input_start |
// tool_input_delta | tool_input_end | tool_call. Final assistant text streams on
// kind == "text_delta" via Delta; a complete tool call (with full input) arrives
// on kind == "tool_call".
type ModelStreamingPayload struct {
	AssistantMessageID string          `json:"assistantMessageId,omitempty"`
	Delta              string          `json:"delta,omitempty"`
	Done               bool            `json:"done,omitempty"`
	Input              json.RawMessage `json:"input,omitempty"`
	Kind               string          `json:"kind"`
	PartID             string          `json:"partId,omitempty"`
	ProviderExecuted   bool            `json:"providerExecuted,omitempty"`
	ToolCallID         string          `json:"toolCallId,omitempty"`
	ToolName           string          `json:"toolName,omitempty"`
}

// ToolUpdatedPayload is the payload of a "tool.updated" event. Kind is one of
// scheduled | started | progress | result | error | batch | raw. The server may
// omit `input` on a scheduled event when the input was already streamed via
// model.streaming/tool_call (it sets inputOmitted=true, inputRef="model_stream").
type ToolUpdatedPayload struct {
	Kind            string          `json:"kind"`
	ToolCallID      string          `json:"toolCallId,omitempty"`
	ToolName        string          `json:"toolName,omitempty"`
	ParentToolCallID string         `json:"parentToolCallId,omitempty"`
	Description     string          `json:"description,omitempty"`
	Input           json.RawMessage `json:"input,omitempty"`
	InputOmitted    bool            `json:"inputOmitted,omitempty"`
	Result          json.RawMessage `json:"result,omitempty"`
	Error           json.RawMessage `json:"error,omitempty"`
	Duration        int64           `json:"duration,omitempty"`
	ElapsedMs       int64           `json:"elapsedMs,omitempty"`
	StdoutTail      string          `json:"stdoutTail,omitempty"`
	StderrTail      string          `json:"stderrTail,omitempty"`
	OutputPreview   json.RawMessage `json:"outputPreview,omitempty"`
}

// TurnCompletedPayload is the payload of a "turn.completed" event. Response
// carries the full final assistant text.
type TurnCompletedPayload struct {
	Response         string          `json:"response"`
	ResultType       string          `json:"resultType,omitempty"`
	TokenCount       int64           `json:"tokenCount,omitempty"`
	ToolCallCount    int64           `json:"toolCallCount,omitempty"`
	HistoryRoundCount int64          `json:"historyRoundCount,omitempty"`
	Duration         int64           `json:"duration,omitempty"`
	Extra            json.RawMessage `json:"-"`
}

// TurnFailedPayload is the payload of a "turn.failed" event. Error may be a
// string or a structured failure object, hence json.RawMessage.
type TurnFailedPayload struct {
	Error     json.RawMessage `json:"error"`
	TurnPhase string          `json:"turnPhase,omitempty"`
}
