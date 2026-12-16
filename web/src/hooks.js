// Small hooks shared by the views.

import { createContext, useContext, useEffect, useRef, useState } from "react";

// ConnectionContext holds the app's one Connection, or a view of it that
// scope made for one gateway in the tree.
export const ConnectionContext = createContext(null);

export function useConnection() {
  return useContext(ConnectionContext);
}

// scope returns a view of conn for the gateway at path ("" for the one
// connected to): its calls go to that gateway, and its onEvent sees only
// that gateway's events. The views below it need not know which gateway
// they show.
export function scope(conn, path) {
  return {
    get status() {
      return conn.status;
    },
    onStatus: (fn) => conn.onStatus(fn),
    call: (method, params) => conn.call(method, params, path),
    onEvent: (fn) => conn.onEvent((e) => (e.source ?? "") === path && fn(e)),
  };
}

// useStatus returns the connection's status and re-renders when it changes.
export function useStatus() {
  const conn = useConnection();
  const [status, setStatus] = useState(conn.status);
  useEffect(() => conn.onStatus(setStatus), [conn]);
  return status;
}

// useEvents calls handler(topic, data, source) for every event the
// connection passes on; source is the path of the gateway it came from, ""
// for the one connected to. The newest handler is used, so it may read the
// component's current state.
export function useEvents(handler) {
  const conn = useConnection();
  const latest = useRef(handler);
  latest.current = handler;
  useEffect(() => conn.onEvent((e) => latest.current(e.topic, e.data, e.source ?? "")), [conn]);
}

// useLoad calls load(conn) when the component mounts, when any of deps
// changes and after every reconnect, since events sent while offline are lost.
// It returns [value, error, setValue].
export function useLoad(load, deps) {
  const conn = useConnection();
  const status = useStatus();
  const [value, setValue] = useState(null);
  const [error, setError] = useState(null);
  useEffect(() => {
    if (status !== "open") return;
    let current = true;
    load(conn).then(
      (v) => current && (setValue(v), setError(null)),
      (err) => current && setError(err),
    );
    return () => {
      current = false;
    };
  }, [conn, status, ...deps]);
  return [value, error, setValue];
}

// useRoute returns the page named by the URL's fragment: {page: "chat"} for
// "#/", {page: "routines"} for "#/routines" or {page: "task", id} for
// "#/tasks/<id>".
export function useRoute() {
  const [hash, setHash] = useState(location.hash);
  useEffect(() => {
    const update = () => setHash(location.hash);
    addEventListener("hashchange", update);
    return () => removeEventListener("hashchange", update);
  }, []);
  if (hash === "#/routines") return { page: "routines" };
  const m = hash.match(/^#\/tasks\/([^/]+)$/);
  return m ? { page: "task", id: decodeURIComponent(m[1]) } : { page: "chat" };
}

// upsert returns list with item replacing the entry of the same id, or added
// at the end.
export function upsert(list, item) {
  const i = list.findIndex((x) => x.id === item.id);
  if (i < 0) return [...list, item];
  const copy = list.slice();
  copy[i] = item;
  return copy;
}
