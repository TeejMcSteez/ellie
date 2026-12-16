// The app's frame: sign-in, then the task list beside the page the URL names.

import { useEffect, useState } from "react";
import { Connection, checkSignedIn } from "./client.js";
import { ConnectionContext, useRoute, useStatus } from "./hooks.js";
import { Approvals } from "./Approvals.jsx";
import { MainChat } from "./Chat.jsx";
import { SignIn } from "./SignIn.jsx";
import { TaskList } from "./TaskList.jsx";
import { TaskView } from "./TaskView.jsx";

export function App() {
  const [signedIn, setSignedIn] = useState(null); // null while checking
  const [error, setError] = useState(null);

  useEffect(() => {
    checkSignedIn().then(setSignedIn, setError);
  }, []);

  if (error) return <p className="notice">Couldn't reach the gateway: {error.message}</p>;
  if (signedIn === null) return null;
  if (!signedIn) return <SignIn onSignedIn={() => setSignedIn(true)} />;
  return <SignedIn />;
}

function SignedIn() {
  const [conn, setConn] = useState(null);
  useEffect(() => {
    const c = new Connection();
    setConn(c);
    return () => c.close();
  }, []);
  if (!conn) return null;
  return (
    <ConnectionContext value={conn}>
      <Layout />
    </ConnectionContext>
  );
}

function Layout() {
  const route = useRoute();
  return (
    <div className="layout">
      <header>
        <a href="#/" className="brand">Ellie</a>
        <StatusDot />
      </header>
      <nav>
        <a href="#/" className={route.page === "chat" ? "current" : ""}>Main chat</a>
        <TaskList currentID={route.page === "task" ? route.id : null} />
      </nav>
      <main>
        <Approvals />
        {route.page === "task" ? <TaskView key={route.id} id={route.id} /> : <MainChat />}
      </main>
    </div>
  );
}

const statusText = { open: "Connected", connecting: "Connecting…", offline: "Offline, retrying" };

function StatusDot() {
  const status = useStatus();
  return <span className={`status ${status}`}>{statusText[status]}</span>;
}
