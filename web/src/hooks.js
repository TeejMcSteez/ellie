// Small hooks shared by the views.

import { createContext, useContext, useEffect, useRef, useState } from "react";

// ConnectionContext holds the app's one Connection.
export const ConnectionContext = createContext(null);

export function useConnection() {
  return useContext(ConnectionContext);
}

// useStatus returns the connection's status and re-renders when it changes.
export function useStatus() {
  const conn = useConnection();
  const [status, setStatus] = useState(conn.status);
  useEffect(() => conn.onStatus(setStatus), [conn]);
  return status;
}

// useEvents calls handler(topic, data) for every event this gateway itself
// publishes; events from gateways it owns are left out. The newest handler is
// used, so it may read the component's current state.
export function useEvents(handler) {
  const conn = useConnection();
  const latest = useRef(handler);
  latest.current = handler;
  useEffect(
    () =>
      conn.onEvent((e) => {
        if (!e.source) latest.current(e.topic, e.data);
      }),
    [conn],
  );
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
// "#/" or {page: "task", id} for "#/tasks/<id>".
export function useRoute() {
  const [hash, setHash] = useState(location.hash);
  useEffect(() => {
    const update = () => setHash(location.hash);
    addEventListener("hashchange", update);
    return () => removeEventListener("hashchange", update);
  }, []);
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
