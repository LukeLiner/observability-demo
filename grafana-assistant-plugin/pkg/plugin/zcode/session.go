package zcode

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// Session is a high-level handle over a single ZCode protocol session.
type Session struct {
	client    *Client
	SessionID string
	Mode      string
}

// CreateSession issues session/create and returns a Session handle.
func (c *Client) CreateSession(ctx context.Context, params SessionCreateParams) (*Session, error) {
	if params.Mode == "" {
		params.Mode = "auto"
	}
	resp, err := c.Request(ctx, MethodSessionCreate, params)
	if err != nil {
		return nil, err
	}
	var result SessionCreateResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, fmt.Errorf("parse session/create result: %w", err)
	}
	if result.Session.SessionID == "" {
		return nil, fmt.Errorf("session/create returned empty sessionId")
	}
	return &Session{client: c, SessionID: result.Session.SessionID, Mode: params.Mode}, nil
}

// Subscribe issues session/subscribe for the session.
func (s *Session) Subscribe(ctx context.Context, deliveryKind string) (int64, error) {
	if deliveryKind == "" {
		deliveryKind = "desktop-continuous"
	}
	resp, err := s.client.Request(ctx, MethodSessionSubscribe, SessionSubscribeParams{
		SessionID:    s.SessionID,
		DeliveryKind: deliveryKind,
	})
	if err != nil {
		return 0, err
	}
	var result SessionSubscribeResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return 0, fmt.Errorf("parse session/subscribe result: %w", err)
	}
	return result.EventSeq, nil
}

// Send issues session/send to start a turn with the given user content.
func (s *Session) Send(ctx context.Context, content string) error {
	_, err := s.client.Request(ctx, MethodSessionSend, SessionSendParams{
		SessionID: s.SessionID,
		Content:   content,
	})
	return err
}

// ToolCall captures a single observed tool invocation.
type ToolCall struct {
	ID     string `json:"id,omitempty"`
	Name   string `json:"name"`
	Input  string `json:"input,omitempty"`
	Status string `json:"status,omitempty"`
	Result string `json:"result,omitempty"`
	Error  string `json:"error,omitempty"`
}

// TurnResult is the aggregated outcome of a single turn.
type TurnResult struct {
	Response    string     `json:"response"`
	Text        string     `json:"text"` // accumulated part.delta text (may duplicate Response)
	ToolCalls   []ToolCall `json:"toolCalls"`
	Error       string     `json:"error,omitempty"`
	TurnPhase   string     `json:"turnPhase,omitempty"`
	TokenCount  int64      `json:"tokenCount,omitempty"`
	Duration    int64      `json:"duration,omitempty"`
}

// RunTurn sends the prompt and consumes "session/event" notifications until the
// turn completes or fails. It accumulates streaming text and tool calls.
func (s *Session) RunTurn(ctx context.Context, prompt string) (*TurnResult, error) {
	if _, err := s.Subscribe(ctx, "desktop-continuous"); err != nil {
		return nil, err
	}
	if err := s.Send(ctx, prompt); err != nil {
		return nil, err
	}

	res := &TurnResult{}
	var textBuilder strings.Builder
	// toolNames/toolInputs remember toolCallId -> name/input so lifecycle events
	// that omit them (started/progress/result/error, or scheduled with input
	// already streamed via model.streaming) can be enriched.
	toolNames := map[string]string{}
	toolInputs := map[string]string{}
	toolIndex := map[string]int{}

	upsertTool := func(id, name, input string) int {
		if i, ok := toolIndex[id]; ok && id != "" {
			if name != "" {
				res.ToolCalls[i].Name = name
			}
			if input != "" {
				res.ToolCalls[i].Input = input
			}
			return i
		}
		res.ToolCalls = append(res.ToolCalls, ToolCall{ID: id, Name: name, Input: input})
		toolIndex[id] = len(res.ToolCalls) - 1
		return len(res.ToolCalls) - 1
	}

	for {
		select {
		case <-ctx.Done():
			return res, ctx.Err()
		case msg, ok := <-s.client.Notifications():
			if !ok {
				return res, fmt.Errorf("zcode notification stream closed")
			}
			if msg.Method != NotificationSessionEvent {
				continue
			}
			var ev SessionEvent
			if err := json.Unmarshal(msg.Params, &ev); err != nil {
				continue
			}
			if ev.SessionID != "" && ev.SessionID != s.SessionID {
				continue
			}
			switch ev.Type {
			case EventPartDelta:
				var p PartDeltaPayload
				if json.Unmarshal(ev.Payload, &p) == nil && p.Field == "text" {
					textBuilder.WriteString(p.Delta)
				}
			case EventModelStreaming:
				var ms ModelStreamingPayload
				if json.Unmarshal(ev.Payload, &ms) != nil {
					continue
				}
				switch ms.Kind {
				case "text_delta":
					textBuilder.WriteString(ms.Delta)
				case "tool_call":
					if ms.ToolCallID != "" {
						if ms.ToolName != "" {
							toolNames[ms.ToolCallID] = ms.ToolName
						}
						if len(ms.Input) > 0 {
							toolInputs[ms.ToolCallID] = summarizeRaw(ms.Input)
						}
					}
				}
			case EventToolUpdated:
				var t ToolUpdatedPayload
				if json.Unmarshal(ev.Payload, &t) != nil {
					continue
				}
				if t.ToolName != "" {
					toolNames[t.ToolCallID] = t.ToolName
				}
				name := t.ToolName
				if name == "" {
					name = toolNames[t.ToolCallID]
				}
				switch t.Kind {
				case "scheduled":
					input := summarizeRaw(t.Input)
					if input == "" {
						input = toolInputs[t.ToolCallID]
					}
					i := upsertTool(t.ToolCallID, name, input)
					res.ToolCalls[i].Status = "scheduled"
				case "started":
					i := upsertTool(t.ToolCallID, name, "")
					res.ToolCalls[i].Status = "started"
				case "result":
					i := upsertTool(t.ToolCallID, name, "")
					res.ToolCalls[i].Status = "result"
					res.ToolCalls[i].Result = summarizeRaw(t.Result)
				case "error":
					i := upsertTool(t.ToolCallID, name, "")
					res.ToolCalls[i].Status = "error"
					res.ToolCalls[i].Error = summarizeError(t.Error)
				}
			case EventTurnCompleted:
				var tc TurnCompletedPayload
				if json.Unmarshal(ev.Payload, &tc) == nil {
					res.Response = tc.Response
					res.TokenCount = tc.TokenCount
					res.Duration = tc.Duration
				}
				res.Text = textBuilder.String()
				if res.Response == "" {
					res.Response = res.Text
				}
				return res, nil
			case EventTurnFailed:
				var tf TurnFailedPayload
				if json.Unmarshal(ev.Payload, &tf) == nil {
					res.Error = summarizeError(tf.Error)
					res.TurnPhase = tf.TurnPhase
				}
				res.Text = textBuilder.String()
				return res, nil
			}
		}
	}
}

// StreamEvent is a single streaming event emitted during a turn.
type StreamEvent struct {
	Type       string `json:"type"` // "delta" | "tool" | "done" | "error"
	Content    string `json:"content,omitempty"`
	ToolCallID string `json:"toolCallId,omitempty"`
	ToolName   string `json:"toolName,omitempty"`
	ToolInput  string `json:"toolInput,omitempty"`
	// ToolStatus is the lifecycle phase for a "tool" event:
	// scheduled | started | progress | result | error | input.
	ToolStatus string `json:"toolStatus,omitempty"`
	ToolResult string `json:"toolResult,omitempty"`
	ToolError  string `json:"toolError,omitempty"`
	ElapsedMs  int64  `json:"elapsedMs,omitempty"`
	Response   string `json:"response,omitempty"`
	Error      string `json:"error,omitempty"`
	Duration   int64  `json:"duration,omitempty"`
}

// RunTurnStream is like RunTurn but emits streaming events as they arrive
// instead of aggregating everything into a single result.
func (s *Session) RunTurnStream(ctx context.Context, prompt string, emit func(StreamEvent)) error {
	if _, err := s.Subscribe(ctx, "desktop-continuous"); err != nil {
		return err
	}
	if err := s.Send(ctx, prompt); err != nil {
		return err
	}

	// toolNames/toolInputs remember toolCallId -> name/input so lifecycle events
	// that omit them (started/progress/result/error, or scheduled with input
	// already streamed via model.streaming) can be enriched.
	toolNames := map[string]string{}
	toolInputs := map[string]string{}

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case msg, ok := <-s.client.Notifications():
			if !ok {
				return fmt.Errorf("zcode notification stream closed")
			}
			if msg.Method != NotificationSessionEvent {
				continue
			}
			var ev SessionEvent
			if err := json.Unmarshal(msg.Params, &ev); err != nil {
				continue
			}
			if ev.SessionID != "" && ev.SessionID != s.SessionID {
				continue
			}
			switch ev.Type {
			case EventPartDelta:
				var p PartDeltaPayload
				if json.Unmarshal(ev.Payload, &p) == nil && p.Field == "text" {
					emit(StreamEvent{Type: "delta", Content: p.Delta})
				}
			case EventModelStreaming:
				var ms ModelStreamingPayload
				if json.Unmarshal(ev.Payload, &ms) != nil {
					continue
				}
				switch ms.Kind {
				case "text_delta":
					// Final assistant text streams token-by-token.
					emit(StreamEvent{Type: "delta", Content: ms.Delta})
				case "tool_call":
					// The model has decided to call a tool. Record its name and
					// full input; the "tool.updated"/scheduled event that follows
					// is the authoritative lifecycle boundary and may omit input.
					if ms.ToolCallID != "" {
						if ms.ToolName != "" {
							toolNames[ms.ToolCallID] = ms.ToolName
						}
						if len(ms.Input) > 0 {
							toolInputs[ms.ToolCallID] = summarizeRaw(ms.Input)
						}
					}
				}
			case EventToolUpdated:
				var t ToolUpdatedPayload
				if json.Unmarshal(ev.Payload, &t) != nil {
					continue
				}
				if t.ToolName != "" {
					toolNames[t.ToolCallID] = t.ToolName
				}
				name := t.ToolName
				if name == "" {
					name = toolNames[t.ToolCallID]
				}
				switch t.Kind {
				case "scheduled":
					input := summarizeRaw(t.Input)
					if input == "" {
						input = toolInputs[t.ToolCallID]
					}
					emit(StreamEvent{Type: "tool", ToolCallID: t.ToolCallID, ToolName: name, ToolStatus: "scheduled", ToolInput: input})
				case "started":
					emit(StreamEvent{Type: "tool", ToolCallID: t.ToolCallID, ToolName: name, ToolStatus: "started"})
				case "progress":
					se := StreamEvent{Type: "tool", ToolCallID: t.ToolCallID, ToolName: name, ToolStatus: "progress", ElapsedMs: t.ElapsedMs}
					if t.StdoutTail != "" {
						se.ToolResult = truncate(t.StdoutTail, 2000)
					} else if t.StderrTail != "" {
						se.ToolError = truncate(t.StderrTail, 2000)
					} else if len(t.OutputPreview) > 0 {
						se.ToolResult = summarizeRaw(t.OutputPreview)
					}
					emit(se)
				case "result":
					emit(StreamEvent{Type: "tool", ToolCallID: t.ToolCallID, ToolName: name, ToolStatus: "result", ToolResult: summarizeRaw(t.Result), ElapsedMs: t.Duration})
				case "error":
					emit(StreamEvent{Type: "tool", ToolCallID: t.ToolCallID, ToolName: name, ToolStatus: "error", ToolError: summarizeError(t.Error)})
				}
			case EventTurnCompleted:
				var tc TurnCompletedPayload
				_ = json.Unmarshal(ev.Payload, &tc)
				emit(StreamEvent{Type: "done", Response: tc.Response, Duration: tc.Duration})
				return nil
			case EventTurnFailed:
				var tf TurnFailedPayload
				_ = json.Unmarshal(ev.Payload, &tf)
				emit(StreamEvent{Type: "error", Error: summarizeError(tf.Error)})
				return nil
			}
		}
	}
}

// summarizeRaw renders a raw JSON tool input/result into a compact,
// human-readable string, truncated to keep SSE frames small. For MCP-style
// results of the form {"content":[{"type":"text","text":"..."}]} it surfaces the
// human-readable text instead of the raw JSON.
func summarizeRaw(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var obj map[string]any
	if json.Unmarshal(raw, &obj) == nil {
		if content, ok := obj["content"].([]any); ok {
			var parts []string
			for _, c := range content {
				if cm, ok := c.(map[string]any); ok {
					if text, ok := cm["text"].(string); ok && text != "" {
						parts = append(parts, text)
					}
				}
			}
			if len(parts) > 0 {
				return truncate(strings.Join(parts, "\n"), 2000)
			}
		}
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err == nil {
		return truncate(buf.String(), 2000)
	}
	return truncate(string(raw), 2000)
}

// summarizeError extracts the human-readable message from a protocol error
// payload of the shape { type, message, ... }.
func summarizeError(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var e struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &e) == nil {
		if e.Message != "" {
			return truncate(e.Message, 2000)
		}
		if e.Type != "" {
			return truncate(e.Type, 2000)
		}
	}
	return truncate(string(raw), 2000)
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}

// Stop asks the server to stop the current turn (best effort).
func (s *Session) Stop(ctx context.Context) {
	_, _ = s.client.Request(ctx, MethodSessionStop, map[string]string{"sessionId": s.SessionID})
}

// Close releases the session (no-op for the underlying client, kept for symmetry).
func (s *Session) Close() {}
