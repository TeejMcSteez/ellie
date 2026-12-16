// The routines page: agents that start on a schedule. Each firing starts an
// ordinary task, which shows in the task list like any other.

import { useState } from "react";
import { upsert, useConnection, useEvents, useLoad } from "./hooks.js";

export function Routines() {
  const [data, error, setData] = useLoad(
    async (conn) => {
      const [list, info] = await Promise.all([conn.call("routine.list"), conn.call("gateway.info")]);
      return { routines: list.routines, agents: info.agents };
    },
    [],
  );
  const [editing, setEditing] = useState(null); // null, "new" or a routine's ID

  const setRoutines = (fn) => setData((d) => d && { ...d, routines: fn(d.routines) });
  useEvents((topic, payload) => {
    if (topic === "routine.updated") setRoutines((list) => upsert(list, payload));
    if (topic === "routine.deleted") setRoutines((list) => list.filter((r) => r.id !== payload.id));
  });

  if (error) return <p className="error">Couldn't load routines: {error.message}</p>;
  if (!data) return null;
  const { routines, agents } = data;
  return (
    <section className="routines">
      <header>
        <h1>Routines</h1>
        {editing === null && agents.length > 0 && <button onClick={() => setEditing("new")}>New routine</button>}
      </header>
      <p className="hint">
        Each time a routine is due, its agent starts a task with the prompt as its brief. A tool that needs your
        approval still waits for you. A routine does not start again while its last task is unfinished.
      </p>
      {agents.length === 0 && <p className="hint">This gateway has no agent besides its coordinator, so it can't run routines.</p>}
      {editing === "new" && <RoutineForm agents={agents} onDone={() => setEditing(null)} />}
      <ul className="routine-list">
        {routines.length === 0 && editing !== "new" && <li className="empty">No routines yet.</li>}
        {routines.map((r) =>
          editing === r.id ? (
            <li key={r.id}>
              <RoutineForm agents={agents} routine={r} onDone={() => setEditing(null)} />
            </li>
          ) : (
            <Routine key={r.id} routine={r} onEdit={editing === null ? () => setEditing(r.id) : null} />
          ),
        )}
      </ul>
    </section>
  );
}

function Routine({ routine: r, onEdit }) {
  const conn = useConnection();
  const [error, setError] = useState(null);
  const [busy, setBusy] = useState(false);

  async function act(method, params) {
    setBusy(true);
    setError(null);
    try {
      await conn.call(method, params);
    } catch (err) {
      setError(err.message);
    }
    setBusy(false);
  }

  const toggle = () => act("routine.update", { ...inputOf(r), enabled: !r.enabled, id: r.id });
  const remove = () => confirm(`Delete the routine "${r.name}"? Its tasks stay.`) && act("routine.delete", { id: r.id });

  return (
    <li className={`routine ${r.enabled ? "" : "off"}`}>
      <div className="line">
        <span className="title">{r.name}</span>
        <code>{r.schedule}</code>
        <span className="muted">{r.agent}</span>
      </div>
      <div className="line muted">
        <span className="next">{r.enabled ? `Next: ${when(r.nextAt)}` : "Off"}</span>
        {r.lastTaskId && <a href={`#/tasks/${encodeURIComponent(r.lastTaskId)}`}>Last task</a>}
      </div>
      <div className="actions">
        <label>
          <input type="checkbox" checked={r.enabled} disabled={busy} onChange={toggle} /> On
        </label>
        <button className="quiet" disabled={busy} onClick={() => act("routine.run", { id: r.id })}>Run now</button>
        {onEdit && <button className="quiet" disabled={busy} onClick={onEdit}>Edit</button>}
        <button className="quiet" disabled={busy} onClick={remove}>Delete</button>
      </div>
      {error && <p className="error">{error}</p>}
    </li>
  );
}

function RoutineForm({ agents, routine, onDone }) {
  const conn = useConnection();
  const [input, setInput] = useState(routine ? inputOf(routine) : { ...blank, agent: agents[0] });
  const [error, setError] = useState(null);
  const [busy, setBusy] = useState(false);
  const set = (field) => (e) => setInput({ ...input, [field]: e.target.type === "checkbox" ? e.target.checked : e.target.value });

  async function submit(e) {
    e.preventDefault();
    setBusy(true);
    try {
      if (routine) await conn.call("routine.update", { ...input, id: routine.id });
      else await conn.call("routine.create", input);
      onDone();
    } catch (err) {
      setError(err.message);
      setBusy(false);
    }
  }

  return (
    <form className="routine-form" onSubmit={submit}>
      <label>
        Name
        <input value={input.name} onChange={set("name")} placeholder="Morning summary" autoFocus />
      </label>
      <label>
        Schedule
        <input value={input.schedule} onChange={set("schedule")} placeholder="0 8 * * 1-5" />
        <span className="hint">
          Minute, hour, day of month, month and weekday, in the gateway's time zone: <code>0 8 * * 1-5</code> is 8 AM
          on weekdays. <code>@daily</code> and <code>@every 2h</code> work too.
        </span>
      </label>
      <label>
        Agent
        <select value={input.agent} onChange={set("agent")}>
          {agents.map((a) => (
            <option key={a}>{a}</option>
          ))}
        </select>
      </label>
      <label>
        Prompt
        <textarea rows={4} value={input.prompt} onChange={set("prompt")} placeholder="What should the agent do each time?" />
      </label>
      <label className="check">
        <input type="checkbox" checked={input.enabled} onChange={set("enabled")} /> On
      </label>
      <div className="actions">
        <button disabled={busy}>{routine ? "Save" : "Create"}</button>
        <button type="button" className="quiet" onClick={onDone}>Cancel</button>
      </div>
      {error && <p className="error">{error}</p>}
    </form>
  );
}

const blank = { name: "", schedule: "", prompt: "", agent: "", enabled: true };

// inputOf returns the fields of a routine that a person sets.
function inputOf(r) {
  return { name: r.name, schedule: r.schedule, prompt: r.prompt, agent: r.agent, enabled: r.enabled };
}

function when(iso) {
  return new Date(iso).toLocaleString(undefined, { weekday: "short", month: "short", day: "numeric", hour: "numeric", minute: "2-digit" });
}
