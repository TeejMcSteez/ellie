// The gateway picker: a list of every gateway in the tree, so the views below
// can show any one of them. It is hidden while there is only one.

import { useConnection, useEvents, useLoad } from "./hooks.js";

// loadTree resolves with [{path, id, up, error}] for the gateway connected to
// and all its descendants, parents before children. A child that is down is
// listed without its own children, since it cannot be asked for them.
async function loadTree(conn) {
  const out = [];
  async function walk(path) {
    const info = await conn.call("gateway.info", {}, path);
    out.push({ path, id: info.id, up: true });
    for (const c of info.children) {
      const child = path ? `${path}/${c.id}` : c.id;
      if (c.up) await walk(child);
      else out.push({ path: child, id: c.id, up: false, error: c.error });
    }
  }
  await walk("");
  return out;
}

export function GatewayPicker({ path, onPick }) {
  const conn = useConnection();
  const [tree, , setTree] = useLoad(loadTree, []);
  useEvents((topic) => {
    if (topic === "gateway.child.up" || topic === "gateway.child.down") {
      loadTree(conn).then(setTree, () => {}); // the next event or reconnect tries again
    }
  });
  if (!tree || tree.length < 2) return null;
  return (
    <label className="picker">
      Gateway{" "}
      <select value={path} onChange={(e) => onPick(e.target.value)}>
        {tree.map((g) => (
          <option key={g.path} value={g.path} disabled={!g.up}>
            {g.path || g.id}
            {g.up ? "" : " (down)"}
          </option>
        ))}
      </select>
    </label>
  );
}
