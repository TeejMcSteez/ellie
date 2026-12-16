# web

The browser UI that `ellie serve` embeds and serves at `/`.

- `src/` holds the app: `main.jsx` starts it, `App.jsx` handles sign-in and
  the layout, and there is one file per view (`Chat.jsx`, `TaskList.jsx`,
  `TaskView.jsx`, `Approvals.jsx`, `Routines.jsx`, `SignIn.jsx`). `client.js` speaks the
  gateway's protocol over one WebSocket, and `hooks.js` has the few hooks the
  views share. Styles are in `style.css`.
- `third_party/` holds React. See below.
- `build/` is the program `go generate ./web` runs. It bundles `src/` with
  esbuild's Go library into `dist/`. Its test fails if `dist/` is stale.
- `dist/` is the built bundle. It is committed so that `go build` needs
  nothing but Go.
- `smoke/` is an optional end-to-end check, run with `make smoke`.

The app shows the main chat, the task list, each task's page with its thread
and what its agent did, the routines page, and tool calls waiting for
approval. Replies stream in
as they are written. A call is never resent after the connection drops; the
app reloads what it shows once it reconnects.

## React

`third_party/` has only the files a production bundle uses, each unchanged
from the package published on npm:

| Package | Version | npm integrity |
| --- | --- | --- |
| react | 19.3.1 | `sha512-QNhWdt7nrgVWWQG58QuGsAR3jv3Hbe4mb4vz7w2csnHavciZJgda1CPNaldF6eVxv90ud3jUXpKlHL69gO38yw==` |
| react-dom | 19.3.1 | `sha512-Y0bARz53lhEC1NMCASs0/j+faB/zqt3R8hpvg1e8+61ZVJ4UL0UdC4cBbXfZMcIuhrfgeILTLe+ZeBCavQPtKQ==` |
| scheduler | 0.28.0 | `sha512-juorfCmIkIw8tT+p5BXSm6PJjQF/ycEYmKyzURCIt/RaZIhL+PulbQ9Yu2z1HdOJDdqDTlxA1+xKBmHXJsczAw==` |

The files kept are each package's `LICENSE`, `package.json` and `index.js`,
plus `react/jsx-runtime.js`, `react-dom/client.js` and the
`*.production.js` files those load from `cjs/`. The bundle defines
`process.env.NODE_ENV` as `"production"`, so the development files are never
needed.

To update React, download each tarball from
`https://registry.npmjs.org/<name>/-/<name>-<version>.tgz`, check it against
the integrity that `https://registry.npmjs.org/<name>/<version>` lists, copy
the same files over, update this table and run `go generate ./web`.
