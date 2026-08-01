package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chenhg5/cc-connect/core"
)

func TestAppServerSession_ApplyThreadRuntimeState(t *testing.T) {
	s := &appServerSession{}
	effort := "xhigh"

	s.applyThreadRuntimeState("/tmp/project", "gpt-5.4", &effort)

	if got := s.GetWorkDir(); got != "/tmp/project" {
		t.Fatalf("GetWorkDir() = %q, want /tmp/project", got)
	}
	if got := s.GetModel(); got != "gpt-5.4" {
		t.Fatalf("GetModel() = %q, want gpt-5.4", got)
	}
	if got := s.GetReasoningEffort(); got != "xhigh" {
		t.Fatalf("GetReasoningEffort() = %q, want xhigh", got)
	}
}

func TestAppServerSession_CommandArgsLimitsCollaboration(t *testing.T) {
	s := &appServerSession{
		url:             "stdio://",
		model:           "gpt-5.6-sol",
		effort:          "high",
		maxAgentThreads: 2,
		maxAgentDepth:   1,
	}
	args := s.commandArgs()
	if !containsSequence(args, []string{"-c", "agents.max_threads=2"}) {
		t.Fatalf("args missing agents.max_threads: %v", args)
	}
	if !containsSequence(args, []string{"-c", "agents.max_depth=1"}) {
		t.Fatalf("args missing agents.max_depth: %v", args)
	}
	if !containsSequence(args, []string{"-c", `model="gpt-5.6-sol"`}) {
		t.Fatalf("args missing configured model: %v", args)
	}
	if !containsSequence(args, []string{"-c", `model_reasoning_effort="high"`}) {
		t.Fatalf("args missing configured reasoning effort: %v", args)
	}
}

func TestAppServerSession_LocalHandshake(t *testing.T) {
	if os.Getenv("CC_CODEX_APP_SERVER_INTEGRATION") != "1" {
		t.Skip("set CC_CODEX_APP_SERVER_INTEGRATION=1 to run the local Codex app-server handshake")
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs", "CodexCLI", "codex.exe")); err != nil {
		t.Skip("local Codex CLI installation not found")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	session, err := newAppServerSession(
		ctx,
		"stdio://",
		t.TempDir(),
		"gpt-5.6-sol",
		"high",
		"yolo",
		"",
		"",
		"",
		nil,
		"",
		"",
		"",
		2,
		1,
	)
	if err != nil {
		t.Fatalf("newAppServerSession() handshake error = %v", err)
	}
	if session.CurrentSessionID() == "" {
		t.Fatal("handshake returned an empty thread id")
	}
	if !session.Alive() {
		t.Fatal("session is not alive after handshake")
	}
	if err := session.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
}

func TestAppServerSession_CollabAgentCallsAreEmittedAsToolEvents(t *testing.T) {
	s := &appServerSession{events: make(chan core.Event, 2)}
	s.handleItemStarted(map[string]any{
		"type":   "collabAgentToolCall",
		"tool":   "spawnAgent",
		"prompt": "Review the extracted legal facts only.",
	})
	started := <-s.events
	if started.Type != core.EventToolUse || started.ToolName != "Agent:spawnAgent" {
		t.Fatalf("started event = %#v", started)
	}
	if started.ToolInput != "Review the extracted legal facts only." {
		t.Fatalf("started tool input = %q", started.ToolInput)
	}

	s.handleItemCompleted(map[string]any{
		"type":   "collabAgentToolCall",
		"tool":   "spawnAgent",
		"status": "completed",
		"agentsStates": map[string]any{
			"thread-reviewer": map[string]any{"status": "completed"},
		},
	})
	completed := <-s.events
	if completed.Type != core.EventToolResult || completed.ToolName != "Agent:spawnAgent" {
		t.Fatalf("completed event = %#v", completed)
	}
	if completed.ToolSuccess == nil || !*completed.ToolSuccess {
		t.Fatalf("completed success = %#v", completed.ToolSuccess)
	}
	if !strings.Contains(completed.ToolResult, "thread-reviewer") {
		t.Fatalf("completed result = %q", completed.ToolResult)
	}
}

func TestAppServerSession_ChildThreadNotificationsCannotFinishRootTurn(t *testing.T) {
	s := &appServerSession{events: make(chan core.Event, 8)}
	s.threadID.Store("thread-root")
	s.stateMu.Lock()
	s.currentTurn = "turn-root"
	s.stateMu.Unlock()

	childTurnStarted, err := json.Marshal(map[string]any{
		"threadId": "thread-child",
		"turn":     map[string]any{"id": "turn-child", "status": "inProgress"},
	})
	if err != nil {
		t.Fatal(err)
	}
	s.handleNotification("turn/started", childTurnStarted)

	childMessage, err := json.Marshal(map[string]any{
		"threadId": "thread-child",
		"turnId":   "turn-child",
		"item": map[string]any{
			"type": "agentMessage",
			"text": "raw reviewer answer that must never reach the user",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	s.handleNotification("item/completed", childMessage)

	childTurnCompleted, err := json.Marshal(map[string]any{
		"threadId": "thread-child",
		"turn":     map[string]any{"id": "turn-child", "status": "completed"},
	})
	if err != nil {
		t.Fatal(err)
	}
	s.handleNotification("turn/completed", childTurnCompleted)

	s.stateMu.Lock()
	currentTurn := s.currentTurn
	pendingCount := len(s.pendingMsgs)
	s.stateMu.Unlock()
	if currentTurn != "turn-root" {
		t.Fatalf("child notification changed currentTurn to %q", currentTurn)
	}
	if pendingCount != 0 {
		t.Fatalf("child agent message entered root pendingMsgs: %d", pendingCount)
	}
	select {
	case event := <-s.events:
		t.Fatalf("child notification emitted root event: %#v", event)
	default:
	}

	rootMessage, err := json.Marshal(map[string]any{
		"threadId": "thread-root",
		"turnId":   "turn-root",
		"item": map[string]any{
			"type": "agentMessage",
			"text": "ROOT_OK",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	s.handleNotification("item/completed", rootMessage)

	rootTurnCompleted, err := json.Marshal(map[string]any{
		"threadId": "thread-root",
		"turn":     map[string]any{"id": "turn-root", "status": "completed"},
	})
	if err != nil {
		t.Fatal(err)
	}
	s.handleNotification("turn/completed", rootTurnCompleted)

	textEvent := <-s.events
	if textEvent.Type != core.EventText || textEvent.Content != "ROOT_OK" {
		t.Fatalf("root text event = %#v", textEvent)
	}
	resultEvent := <-s.events
	if resultEvent.Type != core.EventResult || !resultEvent.Done {
		t.Fatalf("root result event = %#v", resultEvent)
	}
}

func TestAppServerSession_ChildThreadIdleAndErrorDoNotAffectRootTurn(t *testing.T) {
	s := &appServerSession{events: make(chan core.Event, 4)}
	s.threadID.Store("thread-root")
	s.stateMu.Lock()
	s.currentTurn = "turn-root"
	s.stateMu.Unlock()

	childIdle, err := json.Marshal(map[string]any{
		"threadId": "thread-child",
		"status":   map[string]any{"type": "idle"},
	})
	if err != nil {
		t.Fatal(err)
	}
	s.handleNotification("thread/status/changed", childIdle)

	childError, err := json.Marshal(map[string]any{
		"threadId": "thread-child",
		"turnId":   "turn-child",
		"error":    map[string]any{"message": "child failed"},
	})
	if err != nil {
		t.Fatal(err)
	}
	s.handleNotification("error", childError)

	s.stateMu.Lock()
	currentTurn := s.currentTurn
	terminalErr := s.terminalErr
	s.stateMu.Unlock()
	if currentTurn != "turn-root" {
		t.Fatalf("child idle changed currentTurn to %q", currentTurn)
	}
	if terminalErr != nil {
		t.Fatalf("child error contaminated root terminal error: %v", terminalErr)
	}
	select {
	case event := <-s.events:
		t.Fatalf("child idle/error emitted root event: %#v", event)
	default:
	}
}

func TestAppServerSession_HandleRateLimitsUpdatedCachesUsage(t *testing.T) {
	s := &appServerSession{}
	raw, err := json.Marshal(appServerRateLimitsResponse{
		RateLimits: appServerRateLimitSnapshot{
			LimitID:   "codex",
			PlanType:  "pro",
			Primary:   &appServerRateLimitWindow{UsedPercent: 25, WindowDurationMins: 15, ResetsAt: 1730947200},
			Secondary: &appServerRateLimitWindow{UsedPercent: 42, WindowDurationMins: 60, ResetsAt: 1730950800},
			Credits:   &appServerCreditsSnapshot{HasCredits: true, Unlimited: false},
		},
	})
	if err != nil {
		t.Fatalf("marshal notification: %v", err)
	}

	s.handleNotification("account/rateLimits/updated", raw)

	report, err := s.GetUsage(context.Background())
	if err != nil {
		t.Fatalf("GetUsage() returned error: %v", err)
	}
	if report.Provider != "codex" {
		t.Fatalf("provider = %q, want codex", report.Provider)
	}
	if report.Plan != "pro" {
		t.Fatalf("plan = %q, want pro", report.Plan)
	}
	if len(report.Buckets) != 1 {
		t.Fatalf("buckets = %d, want 1", len(report.Buckets))
	}
	if got := report.Buckets[0].Name; got != "codex" {
		t.Fatalf("bucket name = %q, want codex", got)
	}
	if got := report.Buckets[0].Windows[0].WindowSeconds; got != 15*60 {
		t.Fatalf("primary window seconds = %d, want %d", got, 15*60)
	}
	if got := report.Buckets[0].Windows[1].UsedPercent; got != 42 {
		t.Fatalf("secondary used percent = %d, want 42", got)
	}
	if report.Credits == nil || !report.Credits.HasCredits {
		t.Fatalf("credits = %#v, want has credits", report.Credits)
	}
}

func TestAppServerSession_HandleThreadTokenUsageUpdatedCachesContextUsage(t *testing.T) {
	s := &appServerSession{}
	raw, err := json.Marshal(appServerThreadTokenUsageNotification{
		ThreadID: "thread-1",
		TurnID:   "turn-1",
		TokenUsage: struct {
			Total              codexTokenUsage `json:"total"`
			Last               codexTokenUsage `json:"last"`
			ModelContextWindow int             `json:"modelContextWindow"`
		}{
			Total: codexTokenUsage{
				TotalTokens:           52011395,
				InputTokens:           51847383,
				CachedInputTokens:     48187904,
				OutputTokens:          164012,
				ReasoningOutputTokens: 78910,
			},
			Last: codexTokenUsage{
				TotalTokens:           41061,
				InputTokens:           40849,
				CachedInputTokens:     36864,
				OutputTokens:          212,
				ReasoningOutputTokens: 32,
			},
			ModelContextWindow: 258400,
		},
	})
	if err != nil {
		t.Fatalf("marshal notification: %v", err)
	}

	s.handleNotification("thread/tokenUsage/updated", raw)

	usage := s.GetContextUsage()
	if usage == nil {
		t.Fatal("GetContextUsage() = nil, want cached context usage")
	}
	if usage.UsedTokens != 41061 {
		t.Fatalf("used tokens = %d, want 41061", usage.UsedTokens)
	}
	if usage.BaselineTokens != codexContextBaselineTokens {
		t.Fatalf("baseline tokens = %d, want %d", usage.BaselineTokens, codexContextBaselineTokens)
	}
	if usage.TotalTokens != 41061 {
		t.Fatalf("total tokens = %d, want 41061", usage.TotalTokens)
	}
	if usage.ContextWindow != 258400 {
		t.Fatalf("context window = %d, want 258400", usage.ContextWindow)
	}
	if usage.CachedInputTokens != 36864 {
		t.Fatalf("cached input tokens = %d, want 36864", usage.CachedInputTokens)
	}
	if usage.InputTokens != 40849 {
		t.Fatalf("input tokens = %d, want 40849", usage.InputTokens)
	}
}

func TestAppServerSession_TurnCompletedFailureEmitsClassifiedCapacityError(t *testing.T) {
	s := &appServerSession{
		events: make(chan core.Event, 2),
	}
	s.stateMu.Lock()
	s.currentTurn = "turn-1"
	s.stateMu.Unlock()

	s.handleNotification("turn/completed", json.RawMessage(`{
		"threadId":"thread-1",
		"turn":{
			"id":"turn-1",
			"status":"failed",
			"items":[],
			"error":{
				"message":"Selected model is at capacity. Please try a different model.",
				"codexErrorInfo":"serverOverloaded"
			}
		}
	}`))

	event := <-s.events
	if event.Type != core.EventError {
		t.Fatalf("event type = %s, want %s", event.Type, core.EventError)
	}
	if event.Error == nil || !strings.Contains(event.Error.Error(), "at capacity") {
		t.Fatalf("event error = %v, want capacity message", event.Error)
	}
	if event.Metadata["codex_error_kind"] != "capacity" {
		t.Fatalf("error kind = %#v, want capacity", event.Metadata["codex_error_kind"])
	}
	if event.Metadata["retryable"] != true {
		t.Fatalf("retryable = %#v, want true", event.Metadata["retryable"])
	}
	select {
	case extra := <-s.events:
		t.Fatalf("unexpected extra event after failed turn: %#v", extra)
	default:
	}
}

func TestNewAppServerAgentError_UsesAdditionalDetailsFallback(t *testing.T) {
	details := "request failed before a primary message was provided"
	err := newAppServerAgentError(&appServerTurnFailure{AdditionalDetails: &details})
	if err == nil || err.Error() != details {
		t.Fatalf("newAppServerAgentError() = %v, want %q", err, details)
	}
}

func TestAppServerSession_ErrorNotificationHonorsWillRetryAndDoesNotDuplicateTerminalError(t *testing.T) {
	s := &appServerSession{events: make(chan core.Event, 3)}
	s.stateMu.Lock()
	s.currentTurn = "turn-1"
	s.stateMu.Unlock()

	retrying := json.RawMessage(`{
		"threadId":"thread-1",
		"turnId":"turn-1",
		"willRetry":true,
		"error":{"message":"temporary disconnect","codexErrorInfo":{"responseStreamDisconnected":{"httpStatusCode":503}}}
	}`)
	s.handleNotification("error", retrying)
	select {
	case event := <-s.events:
		t.Fatalf("retrying notification emitted terminal event: %#v", event)
	default:
	}

	terminal := json.RawMessage(`{
		"threadId":"thread-1",
		"turnId":"turn-1",
		"willRetry":false,
		"error":{"message":"Selected model is at capacity. Please try a different model.","codexErrorInfo":"serverOverloaded"}
	}`)
	s.handleNotification("error", terminal)
	select {
	case event := <-s.events:
		t.Fatalf("terminal notification completed the turn early: %#v", event)
	default:
	}

	s.handleNotification("turn/completed", json.RawMessage(`{
		"threadId":"thread-1",
		"turn":{"id":"turn-1","status":"failed","items":[],"error":null}
	}`))
	first := <-s.events
	if first.Type != core.EventError || first.Metadata["codex_error_kind"] != "capacity" {
		t.Fatalf("terminal event = %#v", first)
	}
	select {
	case extra := <-s.events:
		t.Fatalf("terminal error emitted twice: %#v", extra)
	default:
	}
}

func TestAppServerSession_InterruptedTurnIsNotReportedAsSuccessText(t *testing.T) {
	s := &appServerSession{events: make(chan core.Event, 2)}
	s.stateMu.Lock()
	s.currentTurn = "turn-1"
	s.pendingMsgs = []string{"partial answer"}
	s.stateMu.Unlock()

	s.handleNotification("turn/completed", json.RawMessage(`{
		"threadId":"thread-1",
		"turn":{"id":"turn-1","status":"interrupted","items":[],"error":null}
	}`))
	event := <-s.events
	if event.Type != core.EventResult || event.Metadata["interrupted"] != true {
		t.Fatalf("interrupted event = %#v", event)
	}
	select {
	case extra := <-s.events:
		t.Fatalf("interrupted turn leaked partial text: %#v", extra)
	default:
	}
}

func TestAppServerSession_CancelTurnSendsProtocolInterrupt(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stdin := &lockedWriteCloser{}
	s := &appServerSession{
		ctx:     ctx,
		cancel:  cancel,
		stdin:   stdin,
		pending: make(map[int64]chan rpcResponseEnvelope),
	}
	s.alive.Store(true)
	s.threadID.Store("thread-1")
	s.stateMu.Lock()
	s.currentTurn = "turn-1"
	s.stateMu.Unlock()

	done := make(chan error, 1)
	go func() { done <- s.CancelTurn() }()
	line := waitForWrittenJSONLine(t, stdin)
	var request struct {
		ID     int64          `json:"id"`
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	if err := json.Unmarshal([]byte(line), &request); err != nil {
		t.Fatalf("decode interrupt request: %v", err)
	}
	if request.Method != "turn/interrupt" {
		t.Fatalf("method = %q, want turn/interrupt", request.Method)
	}
	if request.Params["threadId"] != "thread-1" || request.Params["turnId"] != "turn-1" {
		t.Fatalf("params = %#v", request.Params)
	}
	s.handleResponse(rpcResponseEnvelope{ID: request.ID, Result: json.RawMessage(`{}`)})
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("CancelTurn() error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("CancelTurn() did not return after interrupt response")
	}
}

func TestAppServerSession_EmitDoesNotDropTerminalEventWhenBufferIsFull(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &appServerSession{ctx: ctx, events: make(chan core.Event, 1)}
	s.events <- core.Event{Type: core.EventThinking, Content: "queued"}

	done := make(chan struct{})
	go func() {
		s.emit(core.Event{Type: core.EventError, Error: errors.New("terminal")})
		close(done)
	}()

	select {
	case <-done:
		t.Fatal("terminal emit returned while the full buffer was not drained")
	case <-time.After(20 * time.Millisecond):
	}
	<-s.events
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("terminal emit did not unblock after buffer drain")
	}
	if event := <-s.events; event.Type != core.EventError {
		t.Fatalf("buffered event type = %s, want error", event.Type)
	}
}

func TestMapAppServerRateLimits_PrefersMultiBucketView(t *testing.T) {
	report := mapAppServerRateLimits(appServerRateLimitsResponse{
		RateLimits: appServerRateLimitSnapshot{
			LimitID:  "legacy",
			PlanType: "team",
			Primary:  &appServerRateLimitWindow{UsedPercent: 99, WindowDurationMins: 15},
		},
		RateLimitsByLimitID: map[string]appServerRateLimitSnapshot{
			"codex": {
				LimitID:   "codex",
				LimitName: "Codex",
				PlanType:  "team",
				Primary:   &appServerRateLimitWindow{UsedPercent: 10, WindowDurationMins: 15},
			},
			"codex_other": {
				LimitID:  "codex_other",
				PlanType: "team",
				Primary:  &appServerRateLimitWindow{UsedPercent: 20, WindowDurationMins: 60},
			},
		},
	})

	if report.Plan != "team" {
		t.Fatalf("plan = %q, want team", report.Plan)
	}
	if len(report.Buckets) != 2 {
		t.Fatalf("buckets = %d, want 2", len(report.Buckets))
	}
	if report.Buckets[0].Name != "Codex" {
		t.Fatalf("first bucket = %q, want Codex", report.Buckets[0].Name)
	}
	if report.Buckets[1].Name != "codex_other" {
		t.Fatalf("second bucket = %q, want codex_other", report.Buckets[1].Name)
	}
}

func TestAppServerSession_HandleRequestUserInputEmitsAskQuestion(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stdin := &lockedWriteCloser{}
	s := &appServerSession{
		events:           make(chan core.Event, 4),
		ctx:              ctx,
		pendingApprovals: make(map[string]chan core.PermissionResult),
		stdin:            stdin,
	}

	s.handleServerRequest(serverRequestProbe(t, `"rui-1"`, "item/tool/requestUserInput", map[string]any{
		"threadId": "thread-1",
		"turnId":   "turn-1",
		"itemId":   "call-1",
		"questions": []any{
			map[string]any{
				"id":       "database",
				"header":   "Database",
				"question": "Which database should we use?",
				"isOther":  true,
				"isSecret": false,
				"options": []any{
					map[string]any{"label": "Postgres", "description": "Use the existing relational database"},
					map[string]any{"label": "SQLite", "description": "Keep it embedded"},
				},
			},
		},
	}))

	var event core.Event
	select {
	case event = <-s.events:
	case <-time.After(time.Second):
		t.Fatal("expected AskUserQuestion event")
	}
	if event.Type != core.EventPermissionRequest {
		t.Fatalf("event type = %s, want %s", event.Type, core.EventPermissionRequest)
	}
	if event.ToolName != "AskUserQuestion" {
		t.Fatalf("tool name = %q, want AskUserQuestion", event.ToolName)
	}
	if event.RequestID != `"rui-1"` {
		t.Fatalf("request id = %q, want raw JSON id", event.RequestID)
	}
	if len(event.Questions) != 1 {
		t.Fatalf("questions = %d, want 1", len(event.Questions))
	}
	q := event.Questions[0]
	if q.Question != "Which database should we use?" || q.Header != "Database" {
		t.Fatalf("question = %#v", q)
	}
	if len(q.Options) != 2 || q.Options[0].Label != "Postgres" || q.Options[1].Description != "Keep it embedded" {
		t.Fatalf("options = %#v", q.Options)
	}
	if stdin.String() != "" {
		t.Fatalf("request_user_input should not write before the answer, got %q", stdin.String())
	}
}

func TestAppServerSession_HandleRequestUserInputWritesCodexResponse(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stdin := &lockedWriteCloser{}
	s := &appServerSession{
		events:           make(chan core.Event, 4),
		ctx:              ctx,
		pendingApprovals: make(map[string]chan core.PermissionResult),
		stdin:            stdin,
	}

	s.handleServerRequest(serverRequestProbe(t, `"rui-2"`, "item/tool/requestUserInput", map[string]any{
		"threadId": "thread-1",
		"turnId":   "turn-1",
		"itemId":   "call-2",
		"questions": []any{
			map[string]any{
				"id":       "database",
				"header":   "Database",
				"question": "Which database should we use?",
				"options": []any{
					map[string]any{"label": "Postgres", "description": "Use the existing relational database"},
					map[string]any{"label": "SQLite", "description": "Keep it embedded"},
				},
			},
		},
	}))

	var event core.Event
	select {
	case event = <-s.events:
	case <-time.After(time.Second):
		t.Fatal("expected AskUserQuestion event")
	}
	if err := s.RespondPermission(event.RequestID, core.PermissionResult{
		Behavior: "allow",
		UpdatedInput: map[string]any{
			"answers": map[string]any{
				"Which database should we use?": "Postgres",
			},
		},
	}); err != nil {
		t.Fatalf("RespondPermission() error = %v", err)
	}

	line := waitForWrittenJSONLine(t, stdin)
	var envelope struct {
		JSONRPC string `json:"jsonrpc"`
		ID      string `json:"id"`
		Result  struct {
			Answers map[string]struct {
				Answers []string `json:"answers"`
			} `json:"answers"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(line), &envelope); err != nil {
		t.Fatalf("decode response %q: %v", line, err)
	}
	if envelope.JSONRPC != "2.0" || envelope.ID != "rui-2" {
		t.Fatalf("envelope = %#v", envelope)
	}
	got := envelope.Result.Answers["database"].Answers
	if len(got) != 1 || got[0] != "Postgres" {
		t.Fatalf("answers[database] = %#v, want [Postgres]", got)
	}
}

var _ interface {
	GetUsage(context.Context) (*core.UsageReport, error)
} = (*appServerSession)(nil)

var _ interface {
	GetContextUsage() *core.ContextUsage
} = (*appServerSession)(nil)

var _ core.AgentSessionCanceller = (*appServerSession)(nil)

type lockedWriteCloser struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (w *lockedWriteCloser) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *lockedWriteCloser) Close() error { return nil }

func (w *lockedWriteCloser) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

var _ io.WriteCloser = (*lockedWriteCloser)(nil)

func serverRequestProbe(t *testing.T, idJSON, method string, params any) map[string]json.RawMessage {
	t.Helper()
	paramsJSON, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	methodJSON, err := json.Marshal(method)
	if err != nil {
		t.Fatalf("marshal method: %v", err)
	}
	return map[string]json.RawMessage{
		"id":     json.RawMessage(idJSON),
		"method": methodJSON,
		"params": paramsJSON,
	}
}

func waitForWrittenJSONLine(t *testing.T, w *lockedWriteCloser) string {
	t.Helper()
	deadline := time.After(time.Second)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-deadline:
			t.Fatalf("timed out waiting for JSON response, buffer=%q", w.String())
		case <-ticker.C:
			for _, line := range strings.Split(w.String(), "\n") {
				line = strings.TrimSpace(line)
				if line != "" {
					return line
				}
			}
		}
	}
}
