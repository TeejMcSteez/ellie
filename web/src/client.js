// The connection to the gateway: one WebSocket that carries method calls and
// events, as described in docs/DESIGN.md under "Protocol".
//
// A call is sent once. If the connection drops before the answer comes, the
// call fails with "connection lost" and is never sent again, because the
// gateway may already have acted on it. After a reconnect the client tells its
// listeners, and the views reload what they show.

const protocolVersion = 1;
const retryDelays = [500, 1000, 2000, 5000, 10000]; // milliseconds, the last one repeats

export class Unauthorized extends Error {}

export class Connection {
  #ws = null;
  #nextID = 1;
  #calls = new Map(); // request id -> {resolve, reject}
  #eventListeners = new Set();
  #statusListeners = new Set();
  #status = "connecting";
  #retries = 0;
  #closed = false;

  constructor() {
    this.#open();
  }

  // status is "connecting", "open" or "offline".
  get status() {
    return this.#status;
  }

  // call sends a method call and resolves with its result. target is the path
  // of the gateway that should answer, such as "work/research"; "" is the one
  // connected to. It rejects with the gateway's error, or with an Error if the
  // connection is not open.
  call(method, params = {}, target = "") {
    if (this.#status !== "open") {
      return Promise.reject(new Error("not connected to the gateway"));
    }
    return this.#send(method, params, target);
  }

  // onEvent registers fn(event) for every event and returns a function that
  // removes it. An event is {source, topic, seq, data}; source is the path of
  // the gateway it came from, missing for the one connected to.
  onEvent(fn) {
    this.#eventListeners.add(fn);
    return () => this.#eventListeners.delete(fn);
  }

  // onStatus registers fn(status) and returns a function that removes it.
  onStatus(fn) {
    this.#statusListeners.add(fn);
    return () => this.#statusListeners.delete(fn);
  }

  close() {
    this.#closed = true;
    this.#ws?.close();
  }

  #open() {
    const scheme = location.protocol === "https:" ? "wss:" : "ws:";
    const ws = new WebSocket(`${scheme}//${location.host}/ws`);
    this.#ws = ws;
    ws.onopen = () => this.#handshake();
    ws.onmessage = (msg) => this.#receive(JSON.parse(msg.data));
    ws.onclose = () => this.#lost();
  }

  async #handshake() {
    try {
      await this.#send("connect", { protocol: protocolVersion });
    } catch (err) {
      console.error("connect refused:", err);
      this.#ws.close();
      return;
    }
    this.#retries = 0;
    this.#setStatus("open");
  }

  #send(method, params, target = "") {
    const id = String(this.#nextID++);
    return new Promise((resolve, reject) => {
      this.#calls.set(id, { resolve, reject });
      this.#ws.send(JSON.stringify({ type: "req", id, method, ...(target && { target }), params }));
    });
  }

  #receive(frame) {
    if (frame.type === "event") {
      for (const fn of this.#eventListeners) fn(frame.event);
      return;
    }
    const call = this.#calls.get(frame.id);
    if (!call) return;
    this.#calls.delete(frame.id);
    if (frame.error) {
      call.reject(new Error(frame.error.message));
    } else {
      call.resolve(frame.result);
    }
  }

  #lost() {
    for (const call of this.#calls.values()) {
      call.reject(new Error("connection lost; check whether it went through before trying again"));
    }
    this.#calls.clear();
    if (this.#closed) return;
    this.#setStatus("offline");
    const delay = retryDelays[Math.min(this.#retries, retryDelays.length - 1)];
    this.#retries++;
    setTimeout(() => {
      this.#setStatus("connecting");
      this.#open();
    }, delay);
  }

  #setStatus(status) {
    this.#status = status;
    for (const fn of this.#statusListeners) fn(status);
  }
}

// checkSignedIn resolves true if the browser holds a valid token. It asks over
// plain HTTP, because a WebSocket refused for a missing token gives the page
// no status code to tell that apart from the gateway being down.
export async function checkSignedIn() {
  const res = await fetch("/rpc", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ method: "gateway.info" }),
  });
  if (res.status === 401) return false;
  if (!res.ok) throw new Error(`the gateway answered ${res.status}`);
  return true;
}

// signIn exchanges a token for the sign-in cookie. A one-time setup token,
// printed by `ellie serve`, is tried first; a long-lived token, such as the
// one `ellie login` saved, works too.
export async function signIn(token) {
  const setup = await postJSON("/auth/setup", { setupToken: token });
  if (setup.ok) return;
  const session = await postJSON("/auth/session", { token });
  if (session.ok) return;
  throw new Unauthorized("that token is not valid");
}

function postJSON(path, body) {
  return fetch(path, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
}
