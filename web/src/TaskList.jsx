// The list of tasks beside every page, newest change first, and below it
// the tasks this gateway started on gateways below it.

import { upsert, useEvents, useLoad } from "./hooks.js";

// TaskList shows the tasks of the gateway in its connection.
// onOpenDelegated(path, taskID) shows a task on the gateway at path, relative
// to this one.
export function TaskList({ currentID, onOpenDelegated }) {
  const [tasks, error, setTasks] = useLoad(
    (conn) => conn.call("task.list", { limit: 50 }).then((r) => r.tasks),
    [],
  );

  useEvents((topic, data) => {
    if (topic === "task.created" || topic === "task.updated") {
      setTasks((list) => byNewest(upsert(list ?? [], data)));
    }
  });

  if (error) return <p className="error">Couldn't load tasks: {error.message}</p>;
  if (!tasks) return null;
  return (
    <>
      <ul className="tasks">
        {tasks.length === 0 && <li className="empty">No tasks yet.</li>}
        {tasks.map((t) => (
          <li key={t.id}>
            <a href={`#/tasks/${encodeURIComponent(t.id)}`} className={t.id === currentID ? "current" : ""}>
              <span className="title">{t.title}</span>
              <StateBadge state={t.state} />
            </a>
          </li>
        ))}
      </ul>
      <Delegations onOpen={onOpenDelegated} />
    </>
  );
}

// Delegations lists the tasks started on gateways below, with the state
// last heard from each. It is hidden while there are none.
function Delegations({ onOpen }) {
  const [list, error, setList] = useLoad(
    (conn) => conn.call("delegation.list", { limit: 50 }).then((r) => r.delegations),
    [],
  );

  useEvents((topic, data) => {
    if (topic === "delegation.updated") {
      setList((l) => byNewest(upsert(l ?? [], data)));
    }
  });

  if (error) return <p className="error">Couldn't load tasks on other gateways: {error.message}</p>;
  if (!list || list.length === 0) return null;
  return (
    <section className="delegations">
      <h2>On other gateways</h2>
      <ul className="tasks">
        {list.map((d) => (
          <li key={d.id}>
            <a
              href={`#/tasks/${encodeURIComponent(d.taskId)}`}
              onClick={(e) => {
                e.preventDefault();
                onOpen(d.gateway, d.taskId);
              }}
            >
              <span className="title">{d.title}</span>
              <span className="gateway">{d.gateway}</span>
              <StateBadge state={d.state} />
            </a>
          </li>
        ))}
      </ul>
    </section>
  );
}

const stateNames = {
  queued: "Queued",
  working: "Working",
  needs_input: "Needs you",
  blocked: "Waiting for a reply",
  done: "Done",
  failed: "Failed",
  canceled: "Canceled",
};

export function StateBadge({ state }) {
  return <span className={`badge ${state}`}>{stateNames[state] ?? state}</span>;
}

function byNewest(tasks) {
  return tasks.toSorted((a, b) => Date.parse(b.updatedAt) - Date.parse(a.updatedAt));
}
