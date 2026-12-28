# aimpact-kit

Building blocks for a desktop customer-service tool. The app reads a shop's
Gmail, drafts replies with the shop's own AI account and never sends mail.

| Directory | What it does |
| --- | --- |
| `app/` | The desktop window, built with [NSGo](https://nsgo.dev) and its `ui` components |
| `models/` | Runs prompts through Pi with the user's API key and no tools, and checks each new Pi |
| `pi/` | Installs and updates the official standalone Pi |
| `gmail-mcp/` | Gmail MCP server for Cloudflare Workers: search, read, draft and label |
| `hub/` | Worker and D1 database the company shares: who may read which mail, and the drafts |
| `worker/` | Deploys the built Worker to the user's Cloudflare account with `cf` |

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

`go tool nsgo test` in `app/` tests the window without showing it, and with
`-target macos` or `-target windows` in a real one, on a desktop nobody is
using meanwhile.

`npm --prefix gmail-mcp run build` refreshes `worker/dist`, which the Go code
embeds. The tests need no accounts. Those of `models/` run the `pi` on `PATH`, or the
one `KIT_PI` names. These are off by default:

- `KIT_PI_DOWNLOAD=1 go test ./pi` installs the official Pi from GitHub.
- `KIT_PI_DOWNLOAD=1 go tool nsgo test` in `app/` also sets the
  AI up with it, and has DeepSeek refuse a made-up key.
