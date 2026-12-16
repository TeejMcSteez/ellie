package gateway

import (
	"context"
	"encoding/json"
	"maps"
	"slices"

	"ellie/internal/chat"
	"ellie/internal/protocol"
	"ellie/internal/run"
	"ellie/internal/task"
)

// The methods every gateway serves. Their params and results are the types
// below; a method that takes or returns nothing uses Empty.
const (
	MethodInfo        = "gateway.info"
	MethodChatSend    = "chat.send"
	MethodChatList    = "chat.list"
	MethodThreadGet   = "thread.get"
	MethodTaskList    = "task.list"
	MethodTaskGet     = "task.get"
	MethodTaskCreate  = "task.create"
	MethodTaskCancel  = "task.cancel"
	MethodTaskMessage = "task.message"
	MethodRunPending  = "run.pending"
	MethodRunApprove  = "run.approve"
	MethodRunDeny     = "run.deny"
	MethodMemoryGet   = "memory.get"
	MethodMemorySet   = "memory.set"

	MethodRoutineList   = "routine.list"
	MethodRoutineCreate = "routine.create"
	MethodRoutineUpdate = "routine.update"
	MethodRoutineDelete = "routine.delete"
	MethodRoutineRun    = "routine.run"
)

// Empty is the params or result of a method that has none.
type Empty struct{}

// InfoResult describes a gateway.
type InfoResult struct {
	ID       string        `json:"id"`
	Agents   []string      `json:"agents"` // those that run tasks and routines, sorted
	Methods  []string      `json:"methods"`
	Children []ChildStatus `json:"children"` // sorted by ID
}

// ChatSendParams is a message from the person to the main conversation.
type ChatSendParams struct {
	Text string `json:"text"`
}

// ChatListParams selects messages from one conversation.
type ChatListParams struct {
	ThreadID string `json:"threadId,omitempty"` // "" for the main conversation
	Before   string `json:"before,omitempty"`
	Limit    int    `json:"limit,omitempty"`
}

// ChatListResult is a page of messages, oldest first.
type ChatListResult struct {
	Messages []chat.Message `json:"messages"`
}

// IDParams names one object.
type IDParams struct {
	ID string `json:"id"`
}

// TaskListParams limits how many tasks are listed.
type TaskListParams struct {
	Limit int `json:"limit,omitempty"`
}

// TaskListResult is the most recently changed tasks first.
type TaskListResult struct {
	Tasks []task.Task `json:"tasks"`
}

// TaskGetResult is a task and the messages of its runs.
type TaskGetResult struct {
	Task       task.Task         `json:"task"`
	Transcript []json.RawMessage `json:"transcript"`
}

// TaskCreateParams is a task the person starts directly.
type TaskCreateParams struct {
	Title string `json:"title"`
	Brief string `json:"brief"`
	Agent string `json:"agent"`
}

// TaskMessageParams is a follow-up from the person to a task that has
// stopped.
type TaskMessageParams struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// RunPendingResult lists the tool calls waiting for approval.
type RunPendingResult struct {
	Approvals []run.Approval `json:"approvals"`
}

// DecisionParams names the tool call being approved or denied.
type DecisionParams struct {
	CallID string `json:"callId"`
}

// MemoryParams is the gateway's notes document.
type MemoryParams struct {
	Text string `json:"text"`
}

func (g *Gateway) methodTable() map[string]Handler {
	return map[string]Handler{
		MethodInfo:        handle(g.info),
		MethodChatSend:    handle(g.chatSend),
		MethodChatList:    handle(g.chatList),
		MethodThreadGet:   handle(g.threadGet),
		MethodTaskList:    handle(g.taskList),
		MethodTaskGet:     handle(g.taskGet),
		MethodTaskCreate:  handle(g.taskCreate),
		MethodTaskCancel:  handle(g.taskCancel),
		MethodTaskMessage: handle(g.taskMessage),
		MethodRunPending:  handle(g.runPending),
		MethodRunApprove:  handle(g.decide(true)),
		MethodRunDeny:     handle(g.decide(false)),
		MethodMemoryGet:   handle(g.memoryGet),
		MethodMemorySet:   handle(g.memorySet),

		MethodRoutineList:   handle(g.routineList),
		MethodRoutineCreate: handle(g.routineCreate),
		MethodRoutineUpdate: handle(g.routineUpdate),
		MethodRoutineDelete: handle(g.routineDelete),
		MethodRoutineRun:    handle(g.routineRun),

		MethodDelegationList: handle(g.delegationList),
	}
}

func (g *Gateway) info(context.Context, Empty) (InfoResult, error) {
	children := make([]ChildStatus, 0, len(g.children))
	for _, id := range slices.Sorted(maps.Keys(g.children)) {
		children = append(children, g.children[id].status())
	}
	return InfoResult{ID: g.id, Agents: nonNil(g.deps.Dispatch.Workers()), Methods: g.Methods(), Children: children}, nil
}

func (g *Gateway) chatSend(ctx context.Context, p ChatSendParams) (chat.Message, error) {
	return g.deps.Dispatch.Send(ctx, p.Text)
}

func (g *Gateway) chatList(ctx context.Context, p ChatListParams) (ChatListResult, error) {
	msgs, err := g.deps.Chat.List(ctx, p.ThreadID, chat.Page{Before: p.Before, Limit: p.Limit})
	return ChatListResult{Messages: nonNil(msgs)}, err
}

func (g *Gateway) threadGet(ctx context.Context, p IDParams) (chat.Thread, error) {
	return g.deps.Chat.Thread(ctx, p.ID)
}

func (g *Gateway) taskList(ctx context.Context, p TaskListParams) (TaskListResult, error) {
	tasks, err := g.deps.Tasks.Recent(ctx, p.Limit)
	return TaskListResult{Tasks: nonNil(tasks)}, err
}

func (g *Gateway) taskGet(ctx context.Context, p IDParams) (TaskGetResult, error) {
	t, err := g.deps.Tasks.Get(ctx, p.ID)
	if err != nil {
		return TaskGetResult{}, err
	}
	transcript, err := g.deps.Tasks.Transcript(ctx, p.ID)
	return TaskGetResult{Task: t, Transcript: nonNil(transcript)}, err
}

func (g *Gateway) taskCreate(ctx context.Context, p TaskCreateParams) (task.Task, error) {
	return g.deps.Dispatch.StartTask(ctx, p.Title, p.Brief, p.Agent)
}

func (g *Gateway) taskCancel(ctx context.Context, p IDParams) (task.Task, error) {
	return g.deps.Dispatch.CancelTask(ctx, p.ID)
}

func (g *Gateway) taskMessage(ctx context.Context, p TaskMessageParams) (task.Task, error) {
	return g.deps.Dispatch.MessageTask(ctx, "", p.ID, p.Text, chat.AuthorUser)
}

func (g *Gateway) runPending(context.Context, Empty) (RunPendingResult, error) {
	return RunPendingResult{Approvals: nonNil(g.deps.Runs.Pending())}, nil
}

func (g *Gateway) decide(approve bool) func(context.Context, DecisionParams) (Empty, error) {
	return func(_ context.Context, p DecisionParams) (Empty, error) {
		if p.CallID == "" {
			return Empty{}, protocol.Errorf(protocol.CodeBadRequest, "callId is empty")
		}
		return Empty{}, g.deps.Runs.Decide(p.CallID, approve)
	}
}

func (g *Gateway) memoryGet(ctx context.Context, _ Empty) (MemoryParams, error) {
	text, err := g.deps.Dispatch.Memory(ctx)
	return MemoryParams{Text: text}, err
}

func (g *Gateway) memorySet(ctx context.Context, p MemoryParams) (Empty, error) {
	return Empty{}, g.deps.Dispatch.SetMemory(ctx, p.Text)
}

// nonNil makes an empty list encode as [] rather than null.
func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
