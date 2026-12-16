// Conversations: the main chat, where the person talks to the coordinator,
// and a task's thread, which shows what the task posted.

import { useEffect, useRef, useState } from "react";
import { upsert, useConnection, useEvents, useLoad } from "./hooks.js";

const mainSession = "main"; // the coordinator's run session, from internal/dispatch

export function MainChat() {
  return (
    <section className="chat">
      <Conversation threadID="" session={mainSession} />
      <Composer
        send={(conn, text) => conn.call("chat.send", { text })}
        placeholder="Message Ellie"
      />
    </section>
  );
}

// Conversation shows the messages of one thread ("" for the main chat) and,
// while an agent in the given run session writes, its reply as it arrives.
export function Conversation({ threadID, session }) {
  const [messages, error, setMessages] = useLoad(
    (conn) => conn.call("chat.list", { threadId: threadID, limit: 200 }).then((r) => r.messages),
    [threadID],
  );
  const [draft, setDraft] = useState(null); // the streaming reply, or null
  const end = useRef(null);

  useEvents((topic, data) => {
    switch (topic) {
      case "message.created":
        if ((data.threadId ?? "") !== threadID) return;
        setMessages((list) => upsert(list ?? [], data));
        if (data.author === "agent") setDraft(null);
        break;
      case "run.started":
        if (data.session === session) setDraft("");
        break;
      case "run.delta":
        if (data.session === session) setDraft((d) => (d ?? "") + data.text);
        break;
      case "run.finished":
        if (data.session === session) setDraft(null);
        break;
    }
  });

  useEffect(() => end.current?.scrollIntoView({ block: "end" }), [messages, draft]);

  if (error) return <p className="error">Couldn't load messages: {error.message}</p>;
  if (!messages) return null;
  return (
    <ol className="messages">
      {messages.length === 0 && <li className="empty">No messages yet.</li>}
      {messages.map((m) => (
        <Message key={m.id} author={m.author} text={m.text} time={m.createdAt} />
      ))}
      {draft !== null && <Message author="agent" text={draft || "…"} writing />}
      <li ref={end} />
    </ol>
  );
}

const authorNames = { user: "You", agent: "Ellie", system: "Ellie, note" };

function Message({ author, text, time, writing }) {
  return (
    <li className={`message ${author}${writing ? " writing" : ""}`}>
      <div className="meta">
        {authorNames[author]}
        {time && <time dateTime={time}>{formatTime(time)}</time>}
      </div>
      <div className="text">{text}</div>
    </li>
  );
}

// Composer is the message box under a conversation; send makes the call
// with what was typed. A message that fails to send stays in the box, so
// nothing typed is lost and nothing is sent twice.
export function Composer({ send: call, placeholder }) {
  const conn = useConnection();
  const [text, setText] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState(null);

  async function send(e) {
    e?.preventDefault();
    if (text.trim() === "" || busy) return;
    setBusy(true);
    try {
      await call(conn, text);
      setText("");
      setError(null);
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy(false);
    }
  }

  function onKeyDown(e) {
    if (e.key === "Enter" && !e.shiftKey) send(e);
  }

  return (
    <form className="composer" onSubmit={send}>
      {error && <p className="error">Not sent: {error}</p>}
      <textarea
        value={text}
        onChange={(e) => setText(e.target.value)}
        onKeyDown={onKeyDown}
        placeholder={placeholder}
        aria-label="Message"
        rows={3}
      />
      <button disabled={busy || text.trim() === ""}>Send</button>
    </form>
  );
}

export function formatTime(iso) {
  return new Date(iso).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });
}
