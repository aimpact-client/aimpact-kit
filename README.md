# aimpact-kit

Building blocks for a desktop customer-service tool. The app reads a shop's
Gmail, drafts replies with the shop's own AI account and never sends mail.

| Directory | What it does |
| --- | --- |
| `app/` | The desktop window, built with [NSGo](https://nsgo.dev) and its `ui` components |
| `sidecar/` | Rust process that runs Pi, Codex or Claude Code through [oar-rs](https://github.com/botiverse/oar-rs), without tools |
| `models/` | Go client for the sidecar, API keys and the safety check for Pi |
| `pi/` | Installs and updates the official standalone Pi |
| `gmail-mcp/` | Gmail MCP server for Cloudflare Workers: search, read, draft and label |
| `worker/` | Deploys the built Worker to the user's Cloudflare account with `cf` |

## Development

You need Go 1.27.5, Rust 1.88 and Node.js 22.19 or later.

```bash
cargo build --manifest-path sidecar/Cargo.toml
npm --prefix gmail-mcp install
npm --prefix gmail-mcp test
KIT_CF="node $PWD/gmail-mcp/node_modules/cf/bin/cf" go test ./...
```

To open the window with made-up mail, run this in `app/`:

```bash
KIT_MODELS_BIN=$PWD/../sidecar/target/debug/kit-models go tool nsgo dev -- --demo
```

`go tool nsgo test` in `app/` tests the window without showing it, and with
`-target macos` or `-target windows` in a real one, on a desktop nobody is
using meanwhile.

`npm --prefix gmail-mcp run build` refreshes `worker/dist`, which the Go code
embeds. The tests need no accounts. These are off by default:

- `KIT_PI_DOWNLOAD=1 go test ./pi` installs the official Pi from GitHub.
- `KIT_PI_DOWNLOAD=1 KIT_MODELS_BIN=… go tool nsgo test` in `app/` also sets the
  AI up with it, and has DeepSeek refuse a made-up key.
- `KIT_NATIVE=codex go test ./models` spends a few tokens of the account that
  `pi`, `codex` or `claude` is signed in to.
