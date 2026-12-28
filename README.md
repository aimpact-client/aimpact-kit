# aimpact-kit

Building blocks for a desktop customer-service tool. The app reads a shop's
Gmail, drafts replies with the shop's own AI account and never sends mail.

| Directory | What it does |
| --- | --- |
| `app/` | The desktop window, built with [NSGo](https://nsgo.dev) and its `ui` components |
| `models/` | Runs prompts through Pi with the user's API key and no tools, and checks each new Pi |
| `pi/` | Installs and updates the official standalone Pi |
| `gmail/` | Signs in to a Gmail mailbox, reads its mail and writes drafts. It cannot send |
| `gmail-check/` | Tells whether a sign-in to Gmail outlasts the seven days of a project in Testing |
| `gmail-mcp/` | Gmail MCP server for Cloudflare Workers: search, read, draft and label |
| `hub/` | Worker and D1 database the company shares: who may read which mail, and the drafts |
| `mail/` | Reads that mail from the hub for the app, and saves drafts to it |
| `mailsync/` | Carries new mail from Gmail to the hub, and confirmed answers back as drafts |
| `worker/` | Deploys the built Worker to the user's Cloudflare account with `cf` |

Decisions that hold today are in [`docs/adr`](docs/adr/), and what comes next is in
[the plan](docs/company-platform-plan.md). Both are in Traditional Chinese.

## Development

You need Go 1.27.5 and Node.js 22.19 or later.

```bash
npm --prefix gmail-mcp install
npm --prefix gmail-mcp test
npm --prefix hub install
npm --prefix hub test
KIT_CF="node $PWD/gmail-mcp/node_modules/cf/bin/cf" go test ./...
```

To open the window with made-up mail, run this in `app/`:

```bash
go tool nsgo dev -- --demo
```

To try the shared mail, start a hub on this computer, with made-up mail and
nobody to sign in to:

```bash
npm --prefix hub run dev
```

Then open <http://127.0.0.1:8787/?as=amy@shop.test> for the page phones use, and
run this in `app/` for the window. `boss`, `ann` and `bob` each see other mail. The
hub keeps its data in `hub/dev/.wrangler`; delete that folder after a change to
`hub/migrations`.

```bash
KIT_HUB=http://127.0.0.1:8787 KIT_HUB_AS=ann@shop.test go tool nsgo dev
```

With `KIT_HUB` set, `go tool nsgo test` also runs the app against that hub, and
`go test ./mailsync` the sync. Give the sync a hub of its own, as it finds the
answers that others confirmed there.

To connect a real mailbox in the settings, sign in as the owner (`boss@shop.test`
on a development hub) and name the file of a Google OAuth client for a desktop
app with `KIT_GOOGLE_CLIENT`. New mail then goes into that hub.

`go tool nsgo test` in `app/` tests the window without showing it, and with
`-target macos` or `-target windows` in a real one, on a desktop nobody is
using meanwhile.

`npm --prefix gmail-mcp run build` refreshes `worker/dist`, which the Go code
embeds. The tests need no accounts. Those of `models/` run the `pi` on `PATH`, or the
one `KIT_PI` names. These are off by default:

- `KIT_PI_DOWNLOAD=1 go test ./pi` installs the official Pi from GitHub.
- `KIT_PI_DOWNLOAD=1 go tool nsgo test` in `app/` also sets the
  AI up with it, and has DeepSeek refuse a made-up key.
