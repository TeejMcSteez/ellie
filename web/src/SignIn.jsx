// The sign-in page, shown while the browser holds no valid token.

import { useState } from "react";
import { signIn } from "./client.js";

export function SignIn({ onSignedIn }) {
  const [token, setToken] = useState("");
  const [error, setError] = useState(null);
  const [busy, setBusy] = useState(false);

  async function submit(e) {
    e.preventDefault();
    setBusy(true);
    try {
      await signIn(token.trim());
      onSignedIn();
    } catch (err) {
      setError(err.message);
      setBusy(false);
    }
  }

  return (
    <form className="signin" onSubmit={submit}>
      <h1>Sign in to Ellie</h1>
      <p>
        Paste the setup token that <code>ellie serve</code> printed, or a token
        that <code>ellie login</code> saved.
      </p>
      <input
        type="password"
        autoComplete="off"
        value={token}
        onChange={(e) => setToken(e.target.value)}
        aria-label="Token"
        autoFocus
      />
      <button disabled={busy || token.trim() === ""}>Sign in</button>
      {error && <p className="error">{error}</p>}
    </form>
  );
}
