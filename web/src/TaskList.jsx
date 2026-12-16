// The list of tasks beside every page, newest change first.

import { upsert, useEvents, useLoad } from "./hooks.js";

export function TaskList({ currentID }) {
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
  );
}

const stateNames = {
  queued: "Queued",
  working: "Working",
  needs_input: "Needs you",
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
