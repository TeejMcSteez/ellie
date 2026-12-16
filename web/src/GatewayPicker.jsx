// The gateway picker: a list of every gateway in the tree, so the views below
// can show any one of them. It is hidden while there is only one.

import { useConnection, useEvents, useLoad } from "./hooks.js";
import { loadTree } from "./tree.js";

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
