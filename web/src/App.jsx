// The app's frame: sign-in, then the task list beside the page the URL names.

import { useEffect, useMemo, useState } from "react";
import { Connection, checkSignedIn } from "./client.js";
import { ConnectionContext, scope, useConnection, useRoute, useStatus } from "./hooks.js";
import { Approvals } from "./Approvals.jsx";
import { MainChat } from "./Chat.jsx";
import { GatewayPicker } from "./GatewayPicker.jsx";
import { Routines } from "./Routines.jsx";
import { SignIn } from "./SignIn.jsx";
import { TaskList } from "./TaskList.jsx";
import { TaskView } from "./TaskView.jsx";
import { joinPath } from "./tree.js";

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

// Layout shows one gateway of the tree at a time; the picker chooses which.
// Task IDs belong to one gateway, so picking another goes to its main chat.
function Layout() {
  const route = useRoute();
  const conn = useConnection();
  const [path, setPath] = useState("");
  const scoped = useMemo(() => scope(conn, path), [conn, path]);
  const pick = (p) => {
    setPath(p);
    location.hash = "#/";
  };
  // open shows the task with the given ID on the gateway at p.
  const open = (p, id) => {
    setPath(p);
    location.hash = `#/tasks/${encodeURIComponent(id)}`;
  };
  return (
    <div className="layout">
      <header>
        <a href="#/" className="brand">Ellie</a>
        <GatewayPicker path={path} onPick={pick} />
        <StatusDot />
      </header>
      <ConnectionContext value={scoped}>
        <nav key={path}>
          <a href="#/" className={route.page === "chat" ? "current" : ""}>Main chat</a>
          <a href="#/routines" className={route.page === "routines" ? "current" : ""}>Routines</a>
          <TaskList
            currentID={route.page === "task" ? route.id : null}
            onOpenDelegated={(rel, id) => open(joinPath(path, rel), id)}
          />
        </nav>
        <main key={path}>
          <ConnectionContext value={conn}>
            <Approvals onOpen={open} />
          </ConnectionContext>
          <Page route={route} />
        </main>
      </ConnectionContext>
    </div>
  );
}

function Page({ route }) {
  switch (route.page) {
    case "task":
      return <TaskView key={route.id} id={route.id} />;
    case "routines":
      return <Routines />;
    default:
      return <MainChat />;
  }
}

const statusText = { open: "Connected", connecting: "Connecting…", offline: "Offline, retrying" };

function StatusDot() {
  const status = useStatus();
  return <span className={`status ${status}`}>{statusText[status]}</span>;
}
