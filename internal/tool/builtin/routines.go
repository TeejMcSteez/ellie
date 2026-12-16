package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"ellie/internal/tool"
)

// Names of the routine tools.
const (
	NameListRoutines  = "list_routines"
	NameSaveRoutine   = "save_routine"
	NameDeleteRoutine = "delete_routine"
)

// Routine is a routine as the routine tools show and take it.
type Routine struct {
	ID       string `json:"id,omitempty"` // empty to create one
	Name     string `json:"name"`
	Schedule string `json:"schedule"`
	Prompt   string `json:"prompt"`
	Agent    string `json:"agent"`
	Enabled  bool   `json:"enabled"`
	Next     string `json:"next,omitempty"` // when it runs next, in the gateway's time zone; set by List and Save
}

// Routines is what the routine tools need.
type Routines interface {
	ListRoutines(ctx context.Context) ([]Routine, error)
	// SaveRoutine creates r when its ID is empty and replaces the routine
	// with that ID otherwise, and returns it as saved.
	SaveRoutine(ctx context.Context, r Routine) (Routine, error)
	DeleteRoutine(ctx context.Context, id string) error
}

// ListRoutines returns list_routines, which shows every routine.
func ListRoutines(routines Routines) tool.Tool {
	spec := tool.Spec{
		Name:        NameListRoutines,
		Description: "List the routines: tasks that start on a schedule. Look here before changing or deleting one.",
		InputSchema: json.RawMessage(`{"type": "object", "properties": {}, "additionalProperties": false}`),
	}
	return tool.Func(spec, func(ctx context.Context, _ struct{}) (tool.Result, error) {
		list, err := routines.ListRoutines(ctx)
		if err != nil {
			return tool.Result{}, err
		}
		if len(list) == 0 {
			return tool.Result{Content: "There are no routines."}, nil
		}
		data, err := json.MarshalIndent(list, "", "  ")
		if err != nil {
			return tool.Result{}, err
		}
		return tool.Result{Content: string(data)}, nil
	})
}

type saveRoutineInput struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Schedule string `json:"schedule"`
	Prompt   string `json:"prompt"`
	Agent    string `json:"agent"`
	Enabled  *bool  `json:"enabled"`
}

// SaveRoutine returns save_routine, which creates a routine or replaces one.
// agents are the names of the agents that may run its tasks.
func SaveRoutine(routines Routines, agents []string) tool.Tool {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"id":       map[string]any{"type": "string", "description": "The routine to change, from list_routines. Leave it out to create a new one."},
			"name":     map[string]any{"type": "string", "description": "A few words naming it; each task it starts has this title."},
			"schedule": map[string]any{"type": "string", "description": "A five-field cron expression in the gateway's time zone, such as 0 8 * * 1-5 for 8:00 on weekdays. At most once a minute."},
			"prompt":   map[string]any{"type": "string", "description": "The brief of each task it starts: what to do and what to bring back."},
			"agent":    map[string]any{"type": "string", "enum": agents, "description": "Which agent runs its tasks."},
			"enabled":  map[string]any{"type": "boolean", "description": "Whether it runs on its schedule. Leave it out for true."},
		},
		"required":             []string{"name", "schedule", "prompt", "agent"},
		"additionalProperties": false,
	}
	spec := tool.Spec{
		Name: NameSaveRoutine,
		Description: "Create a routine, which starts a task on a schedule, or change one. " +
			"To change one, give its id and every field, the ones you keep as they are.",
		InputSchema: mustJSON(schema),
	}
	return tool.Func(spec, func(ctx context.Context, in saveRoutineInput) (tool.Result, error) {
		r := Routine{ID: in.ID, Name: in.Name, Schedule: in.Schedule, Prompt: in.Prompt, Agent: in.Agent, Enabled: in.Enabled == nil || *in.Enabled}
		saved, err := routines.SaveRoutine(ctx, r)
		if err != nil {
			return tool.Result{}, err
		}
		when := "It is off."
		if saved.Next != "" {
			when = "It runs next at " + saved.Next + "."
		}
		return tool.Result{Content: fmt.Sprintf("Saved routine %s, %q. %s", saved.ID, saved.Name, when)}, nil
	})
}

type deleteRoutineInput struct {
	ID string `json:"id"`
}

// DeleteRoutine returns delete_routine. It needs approval, since a deleted
// routine cannot be brought back.
func DeleteRoutine(routines Routines) tool.Tool {
	spec := tool.Spec{
		Name:        NameDeleteRoutine,
		Description: "Delete a routine for good. To pause one instead, save it with enabled false.",
		InputSchema: json.RawMessage(`{
			"type": "object",
			"properties": {"id": {"type": "string", "description": "The routine to delete, from list_routines."}},
			"required": ["id"],
			"additionalProperties": false
		}`),
		NeedsApproval: true,
	}
	return tool.Func(spec, func(ctx context.Context, in deleteRoutineInput) (tool.Result, error) {
		if strings.TrimSpace(in.ID) == "" {
			return tool.Result{Content: "Give the id of the routine to delete.", IsError: true}, nil
		}
		if err := routines.DeleteRoutine(ctx, in.ID); err != nil {
			return tool.Result{}, err
		}
		return tool.Result{Content: fmt.Sprintf("Deleted routine %s.", in.ID)}, nil
	})
}
