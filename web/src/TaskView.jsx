// One task: its brief, plan, report and thread, and what its agent did.

import { useState } from "react";
import { Composer, Conversation } from "./Chat.jsx";
import { StateBadge } from "./TaskList.jsx";
import { useConnection, useEvents, useLoad } from "./hooks.js";

// The states a task can be canceled in, and those that take a follow-up.
const cancelable = new Set(["queued", "working", "needs_input", "blocked"]);
const followable = new Set(["blocked", "done", "failed"]);

export function TaskView({ id }) {
  const conn = useConnection();
  const [got, error, setGot] = useLoad((c) => c.call("task.get", { id }), [id]);
  const [cancelError, setCancelError] = useState(null);

  useEvents((topic, data) => {
    if (topic === "task.updated" && data.id === id) {
      setGot((g) => g && { ...g, task: data });
    }
  });

  if (error) return <p className="error">Couldn't load the task: {error.message}</p>;
  if (!got) return null;
  const { task, transcript } = got;

  async function cancel() {
    try {
      await conn.call("task.cancel", { id });
      setCancelError(null);
    } catch (err) {
      setCancelError(err.message);
    }
  }

  return (
    <article className="task">
      <header>
        <h1>{task.title}</h1>
        <StateBadge state={task.state} />
        {cancelable.has(task.state) && (
          <button className="quiet" onClick={cancel}>Cancel task</button>
        )}
      </header>
      {cancelError && <p className="error">Not canceled: {cancelError}</p>}
      <p className="brief">{task.brief}</p>

      {task.steps.length > 0 && (
        <ol className="steps">
          {task.steps.map((s, i) => (
            <li key={i} className={s.done ? "done" : ""}>{s.text}</li>
          ))}
        </ol>
      )}

      {task.report && (
        <section className="report">
          <h2>{task.state === "blocked" ? "Question" : "Report"}</h2>
          <div className="text">{task.report}</div>
        </section>
      )}

      <section>
        <h2>Thread</h2>
        <Conversation threadID={task.threadId} session={task.id} />
        {followable.has(task.state) && (
          <Composer
            send={(c, text) => c.call("task.message", { id, text })}
            placeholder={task.state === "blocked" ? "Answer the task's question" : "Ask the task for more"}
          />
        )}
      </section>

      {transcript.length > 0 && (
        <details className="transcript">
          <summary>What the agent did</summary>
          <Transcript messages={transcript} />
        </details>
      )}
    </article>
  );
}

// Transcript lists the model messages of the task's runs: what the agent
// wrote, the tools it called and what they returned. It is loaded with the
// task and not updated live; reopen the task to see newer runs.
function Transcript({ messages }) {
  const parts = messages.flatMap((m) => m.parts.map((p) => ({ role: m.role, ...p })));
  return (
    <ol>
      {parts.map((p, i) => (
        <li key={i} className={`part ${p.role}`}>
          {p.text && <div className="text">{p.text}</div>}
          {p.toolCall && (
            <div>
              Called <code>{p.toolCall.name}</code> <code className="input">{JSON.stringify(p.toolCall.input)}</code>
            </div>
          )}
          {p.toolResult && (
            <div className={p.toolResult.isError ? "error" : ""}>
              Result: <span className="text">{p.toolResult.content}</span>
            </div>
          )}
        </li>
      ))}
    </ol>
  );
}
