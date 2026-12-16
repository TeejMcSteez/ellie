// The tree of gateways below the one connected to, as the views see it.

// joinPath returns the path of rel as seen from the gateway at path:
// joinPath("work", "lab") is "work/lab", and joinPath("", "work") is "work".
export function joinPath(path, rel) {
  return path && rel ? `${path}/${rel}` : path || rel;
}

// loadTree resolves with [{path, id, up, error}] for the gateway connected to
// and all its descendants, parents before children. A child that is down is
// listed without its own children, since it cannot be asked for them.
export async function loadTree(conn) {
  const out = [];
  async function walk(path) {
    const info = await conn.call("gateway.info", {}, path);
    out.push({ path, id: info.id, up: true });
    for (const c of info.children) {
      const child = joinPath(path, c.id);
      if (c.up) await walk(child);
      else out.push({ path: child, id: c.id, up: false, error: c.error });
    }
  }
  await walk("");
  return out;
}
