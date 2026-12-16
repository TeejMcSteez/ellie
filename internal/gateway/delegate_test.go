package gateway

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"ellie/internal/chat"
	"ellie/internal/protocol"
	"ellie/internal/provider/fake"
	"ellie/internal/task"
)

// TestDelegateToChild has root's coordinator start a task on its child
// work, and work's report come back to root's main conversation.
func TestDelegateToChild(t *testing.T) {
	dir := t.TempDir()
	root, _ := newTest(t, []fake.Turn{
		fake.Call("c1", "start_task", `{"title":"Lab results","brief":"Read them.","agent":"work/worker"}`),
		fake.Text("I've asked work."),
		fake.Text("Work says all clear."),
	}, nil)
	work := func(ctx context.Context) (Child, error) {
		g, st, err := newGateway(ctx, filepath.Join(dir, "work.db"), "work", nil, []fake.Turn{fake.Text("All clear.")})
		if err != nil {
			return nil, err
		}
		return localChild{g, st}, nil
	}
	if err := root.Mount("work", work); err != nil {
		t.Fatal(err)
	}
	events, err := root.Events(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	start(t, root)
	waitUp(t, root, "work")

	call(t, root, MethodChatSend, ChatSendParams{Text: "Ask work about my results."}, nil)
	waitEvent(t, events, func(e protocol.Event) bool {
		var m chat.Message
		return e.Source == "" && e.Topic == chat.TopicMessageCreated && json.Unmarshal(e.Data, &m) == nil &&
			m.Text == "Work says all clear."
	})

	var list DelegationListResult
	call(t, root, MethodDelegationList, TaskListParams{}, &list)
	if len(list.Delegations) != 1 {
		t.Fatalf("delegations = %+v, want one", list.Delegations)
	}
	if d := list.Delegations[0]; d.Gateway != "work" || d.Agent != "worker" || d.Title != "Lab results" || d.State != task.Done {
		t.Errorf("delegation = %+v, want work's worker done with Lab results", d)
	}

	// The task and its thread are work's; root has none of its own.
	var mine TaskListResult
	call(t, root, MethodTaskList, TaskListParams{}, &mine)
	if len(mine.Tasks) != 0 {
		t.Errorf("root has %d tasks, want none", len(mine.Tasks))
	}
	var main ChatListResult
	call(t, root, MethodChatList, ChatListParams{}, &main)
	var note bool
	for _, m := range main.Messages {
		note = note || m.Author == chat.AuthorSystem && strings.Contains(m.Text, "on gateway work) is done. Its report:\n\nAll clear.")
	}
	if !note {
		t.Errorf("root's main conversation has no note of work's report: %+v", main.Messages)
	}
}
