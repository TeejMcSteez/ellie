// Tool calls waiting for the person to approve or deny them, on every
// gateway in the tree. They show above every page, because a waiting run is
// stuck until someone decides, and a task started on another gateway waits
// there.

import { useState } from "react";
import { useConnection, useEvents, useLoad } from "./hooks.js";
import { loadTree } from "./tree.js";

// loadPending resolves with the waiting calls of every gateway that is up,
// each with the path of the gateway it waits on.
async function loadPending(conn) {
  const tree = await loadTree(conn);
  const lists = await Promise.all(
    tree
      .filter((g) => g.up)
      .map((g) => conn.call("run.pending", {}, g.path).then((r) => r.approvals.map((a) => ({ ...a, path: g.path })))),
  );
  return lists.flat();
}

// Approvals needs the connection to the whole tree, not one scoped to a
// gateway. onOpen(path, taskID) shows a task on the gateway at path.
export function Approvals({ onOpen }) {
  const conn = useConnection();
  const [pending, error, setPending] = useLoad(loadPending, []);

  const remove = (keep) => setPending((list) => (list ?? []).filter(keep));

  useEvents((topic, data, path) => {
    switch (topic) {
      case "approval.requested":
        setPending((list) => [
          ...(list ?? []).filter((a) => a.path !== path || a.callId !== data.call.id),
          { path, callId: data.call.id, runId: data.runId, session: data.session, tool: data.call.name, input: data.call.input },
        ]);
        break;
      case "run.tool_result":
        remove((a) => a.path !== path || a.callId !== data.result.callId);
        break;
      case "run.finished":
        remove((a) => a.path !== path || a.runId !== data.runId);
        break;
      case "gateway.child.up":
        loadPending(conn).then(setPending, () => {}); // the next event or reconnect tries again
        break;
    }
  });

  if (error) return <p className="error">Couldn't load approvals: {error.message}</p>;
  if (!pending || pending.length === 0) return null;
  return (
    <section className="approvals" aria-label="Waiting for your approval">
      {pending.map((a) => (
        <Approval
          key={`${a.path}:${a.callId}`}
          approval={a}
          onOpen={onOpen}
          onDecided={() => remove((x) => x.path !== a.path || x.callId !== a.callId)}
        />
      ))}
    </section>
  );
}

function Approval({ approval, onOpen, onDecided }) {
  const conn = useConnection();
  const [error, setError] = useState(null);
  const [busy, setBusy] = useState(false);

  async function decide(method) {
    setBusy(true);
    try {
      await conn.call(method, { callId: approval.callId }, approval.path);
      onDecided();
    } catch (err) {
      setError(err.message);
      setBusy(false);
    }
  }

  const gateway = approval.path ? ` on gateway ${approval.path}` : "";
  const where = approval.session === "main" ? `the main chat${gateway}` : (
    <a
      href={`#/tasks/${encodeURIComponent(approval.session)}`}
      onClick={(e) => {
        e.preventDefault();
        onOpen(approval.path, approval.session);
      }}
    >
      a task{gateway}
    </a>
  );
  return (
    <div className="approval">
      <p>
        An agent in {where} wants to use <code>{approval.tool}</code> with
      </p>
      <pre>{JSON.stringify(approval.input, null, 2)}</pre>
      <button onClick={() => decide("run.approve")} disabled={busy}>Approve</button>
      <button className="quiet" onClick={() => decide("run.deny")} disabled={busy}>Deny</button>
      {error && <p className="error">{error}</p>}
    </div>
  );
}
