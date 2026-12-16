// Package builtin holds the tools every gateway offers its agents. Each tool
// calls a small interface declared here, which the gateway's wiring fills
// with the real services, so the tools stay testable with fakes and builtin
// imports nothing but tool.
package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"ellie/internal/tool"
)

// Names of the built-in tools, as agents are configured with them.
const (
	NameStartTask    = "start_task"
	NameMessageTask  = "message_task"
	NameUpdateTask   = "update_task"
	NameWaitForReply = "wait_for_reply"
	NameMemoryWrite  = "memory_write"
)

// Step is one line of a task's plan.
type Step struct {
	Text string `json:"text"`
	Done bool   `json:"done"`
}

// Tasks is what the task tools need.
type Tasks interface {
	// StartTask queues a task for the named agent and returns a few words
	// that name it, such as its ID.
	StartTask(ctx context.Context, title, brief, agent string) (string, error)
	// MessageTask sends text to a task that has stopped, which runs again
	// with it, and returns a few words that say so. gateway is the path of
	// the gateway below that runs the task, or "" for this one.
	MessageTask(ctx context.Context, gateway, taskID, text string) (string, error)
	// SetSteps replaces a task's steps.
	SetSteps(ctx context.Context, taskID string, steps []Step) error
	// Ask records question as what a task waits for. The task stops, waiting
	// for a reply, when its run ends.
	Ask(ctx context.Context, taskID, question string) error
}

// Memory is what memory_write needs.
type Memory interface {
	// SetMemory replaces the gateway's notes document.
	SetMemory(ctx context.Context, text string) error
}

type startTaskInput struct {
	Title string `json:"title"`
	Brief string `json:"brief"`
	Agent string `json:"agent"`
}

// StartTask returns start_task, which hands a piece of work to one of
// agents, the names of the agents that may run tasks.
func StartTask(tasks Tasks, agents []string) tool.Tool {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"title": map[string]any{"type": "string", "description": "A few words naming the work."},
			"brief": map[string]any{"type": "string", "description": "Everything the agent needs to know: what to do, what is already known, what to bring back."},
			"agent": map[string]any{"type": "string", "enum": agents, "description": "Which agent does the work. A name with a gateway's path in front, such as work/researcher, runs the task on that gateway."},
		},
		"required":             []string{"title", "brief", "agent"},
		"additionalProperties": false,
	}
	spec := tool.Spec{
		Name: NameStartTask,
		Description: "Start a task: hand a piece of work to an agent that runs on its own. " +
			"Its report comes back to you as a message when it finishes, so do not wait for it.",
		InputSchema: mustJSON(schema),
	}
	return tool.Func(spec, func(ctx context.Context, in startTaskInput) (tool.Result, error) {
		id, err := tasks.StartTask(ctx, in.Title, in.Brief, in.Agent)
		if err != nil {
			return tool.Result{}, err
		}
		return tool.Result{Content: fmt.Sprintf("Started task %s.", id)}, nil
	})
}

type messageTaskInput struct {
	TaskID  string `json:"task_id"`
	Gateway string `json:"gateway"`
	Text    string `json:"text"`
}

// MessageTask returns message_task, which sends a follow-up to a task that
// is done, failed or waiting for a reply, so that its agent picks it up
// again.
func MessageTask(tasks Tasks) tool.Tool {
	spec := tool.Spec{
		Name: NameMessageTask,
		Description: "Send a follow-up to a task that has stopped: one that is done, failed, or waiting for a reply to its question. " +
			"Its agent reads your message after everything it did so far and carries on; its new report comes back to you like the first. " +
			"For a task on another gateway, give that gateway's path as start_task told you.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"task_id": {"type": "string", "description": "The task's ID."},
				"gateway": {"type": "string", "description": "The path of the gateway that runs the task, such as work; leave it out for a task on this gateway."},
				"text": {"type": "string", "description": "What the agent should know or do next: an answer to its question, a correction or more work."}
			},
			"required": ["task_id", "text"],
			"additionalProperties": false
		}`),
	}
	return tool.Func(spec, func(ctx context.Context, in messageTaskInput) (tool.Result, error) {
		if strings.TrimSpace(in.Text) == "" {
			return tool.Result{Content: "The follow-up has no text.", IsError: true}, nil
		}
		what, err := tasks.MessageTask(ctx, in.Gateway, in.TaskID, in.Text)
		if err != nil {
			return tool.Result{}, err
		}
		return tool.Result{Content: what}, nil
	})
}

type waitForReplyInput struct {
	Question string `json:"question"`
}

// WaitForReply returns wait_for_reply, with which the agent running the task
// with ID taskID asks a question and stops the task until it is answered.
func WaitForReply(tasks Tasks, taskID string) tool.Tool {
	spec := tool.Spec{
		Name: NameWaitForReply,
		Description: "Ask whoever gave you this task a question you cannot go on without, and stop the task until they answer. " +
			"Ask one clear question, then end your turn with a short note of where the work stands. " +
			"When the answer comes you carry on from here, with everything you did so far.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"properties": {"question": {"type": "string"}},
			"required": ["question"],
			"additionalProperties": false
		}`),
	}
	return tool.Func(spec, func(ctx context.Context, in waitForReplyInput) (tool.Result, error) {
		if strings.TrimSpace(in.Question) == "" {
			return tool.Result{Content: "The question is empty.", IsError: true}, nil
		}
		if err := tasks.Ask(ctx, taskID, in.Question); err != nil {
			return tool.Result{}, err
		}
		return tool.Result{Content: "Saved your question. Now end your turn with a short note of where the work stands."}, nil
	})
}

type updateTaskInput struct {
	Steps []Step `json:"steps"`
}

// UpdateTask returns update_task, which replaces the steps of the task with
// ID taskID: the task the calling agent is running.
func UpdateTask(tasks Tasks, taskID string) tool.Tool {
	spec := tool.Spec{
		Name: NameUpdateTask,
		Description: "Set the steps of your plan for this task, with the ones you have finished marked done. " +
			"Send the whole list each time; it replaces the last one.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"properties": {
				"steps": {
					"type": "array",
					"items": {
						"type": "object",
						"properties": {
							"text": {"type": "string"},
							"done": {"type": "boolean"}
						},
						"required": ["text", "done"],
						"additionalProperties": false
					}
				}
			},
			"required": ["steps"],
			"additionalProperties": false
		}`),
	}
	return tool.Func(spec, func(ctx context.Context, in updateTaskInput) (tool.Result, error) {
		for i, st := range in.Steps {
			if strings.TrimSpace(st.Text) == "" {
				return tool.Result{Content: fmt.Sprintf("Step %d has no text.", i+1), IsError: true}, nil
			}
		}
		if err := tasks.SetSteps(ctx, taskID, in.Steps); err != nil {
			return tool.Result{}, err
		}
		return tool.Result{Content: fmt.Sprintf("Saved %d steps.", len(in.Steps))}, nil
	})
}

type memoryWriteInput struct {
	Text string `json:"text"`
}

// MemoryWrite returns memory_write, which replaces the gateway's notes.
func MemoryWrite(memory Memory) tool.Tool {
	spec := tool.Spec{
		Name: NameMemoryWrite,
		Description: "Replace your notes with new text. Your current notes are in your instructions; " +
			"to add to them, send them back whole with the change. Keep what the person told you and what you will need next time.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"properties": {"text": {"type": "string"}},
			"required": ["text"],
			"additionalProperties": false
		}`),
	}
	return tool.Func(spec, func(ctx context.Context, in memoryWriteInput) (tool.Result, error) {
		if err := memory.SetMemory(ctx, in.Text); err != nil {
			return tool.Result{}, err
		}
		return tool.Result{Content: "Saved your notes."}, nil
	})
}

// mustJSON encodes a schema built from maps and slices, which cannot fail.
func mustJSON(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		panic("builtin: encode schema: " + err.Error())
	}
	return data
}
