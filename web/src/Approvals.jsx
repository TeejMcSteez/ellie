// Tool calls waiting for the person to approve or deny them. They show above
// every page, because a waiting run is stuck until someone decides.

import { useState } from "react";
import { useConnection, useEvents, useLoad } from "./hooks.js";

export function Approvals() {
  const [pending, error, setPending] = useLoad(
    (conn) => conn.call("run.pending").then((r) => r.approvals),
    [],
  );

  const remove = (keep) => setPending((list) => (list ?? []).filter(keep));

  useEvents((topic, data) => {
    switch (topic) {
      case "approval.requested":
        setPending((list) => [
          ...(list ?? []).filter((a) => a.callId !== data.call.id),
          { callId: data.call.id, runId: data.runId, session: data.session, tool: data.call.name, input: data.call.input },
        ]);
        break;
      case "run.tool_result":
        remove((a) => a.callId !== data.result.callId);
        break;
      case "run.finished":
        remove((a) => a.runId !== data.runId);
        break;
    }
  });

  if (error) return <p className="error">Couldn't load approvals: {error.message}</p>;
  if (!pending || pending.length === 0) return null;
  return (
    <section className="approvals" aria-label="Waiting for your approval">
      {pending.map((a) => (
        <Approval key={a.callId} approval={a} onDecided={() => remove((x) => x.callId !== a.callId)} />
      ))}
    </section>
  );
}

function Approval({ approval, onDecided }) {
  const conn = useConnection();
  const [error, setError] = useState(null);
  const [busy, setBusy] = useState(false);

  async function decide(method) {
    setBusy(true);
    try {
      await conn.call(method, { callId: approval.callId });
      onDecided();
    } catch (err) {
      setError(err.message);
      setBusy(false);
    }
  }

  const where = approval.session === "main" ? "the main chat" : (
    <a href={`#/tasks/${encodeURIComponent(approval.session)}`}>a task</a>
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
