//! One JSON object per line on stdin, one per line on stdout.
//!
//! Requests carry an `id` and an `op`. Each request ends with exactly one
//! `result` or `error` line with the same `id`. Closing stdin cancels
//! outstanding work and stops the agents.
//!
//! Prompts contain untrusted customer mail, so an agent is only added here once
//! the Go tests show that it sends the model no tools.

mod pi;

use oar::{
    Environment, Error, FailureClass,
    local::{Agent, Login, Pool, PoolOptions, Prompt, SearchPath, Target},
};
use pi::Pi;
use serde::Deserialize;
use serde_json::{Value, json};
use std::{
    collections::{BTreeMap, HashMap},
    path::PathBuf,
    sync::{
        Arc, Mutex,
        atomic::{AtomicBool, Ordering},
    },
    time::Duration,
};
use tokio::{
    io::{AsyncBufReadExt, AsyncWriteExt, BufReader},
    sync::mpsc,
};
use tokio_util::sync::CancellationToken;

const AGENTS: [Agent; 2] = [Agent::Codex, Agent::Claude];
const TIMEOUT: Duration = Duration::from_secs(180);

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Connection {
    agent: String,
    executable: PathBuf,
    #[serde(default)]
    env: BTreeMap<String, String>,
}

#[derive(Deserialize)]
#[serde(tag = "op", rename_all = "snake_case", deny_unknown_fields)]
enum Op {
    Discover,
    Status {
        connection: Connection,
    },
    Models {
        connection: Connection,
    },
    Complete {
        connection: Connection,
        instructions: String,
        text: String,
        model: Option<String>,
        effort: Option<String>,
    },
    Cancel {
        target: u64,
    },
}

impl Connection {
    fn pi(&self) -> oar::Result<Option<Pi>> {
        if self.agent != "pi" {
            return Ok(None);
        }
        let env = self.env.iter().map(|(k, v)| (k.clone(), Some(v.clone())));
        Pi::new(self.executable.clone(), env.collect()).map(Some)
    }

    fn target(self) -> oar::Result<Target> {
        let agent = AGENTS
            .into_iter()
            .find(|a| a.id() == self.agent)
            .ok_or(Error::UnknownRuntime(self.agent))?;
        let mut target = Target::new(agent, self.executable);
        target
            .env
            .extend(self.env.into_iter().map(|(k, v)| (k, Some(v))));
        // `--tools ""` alone leaves the advisor tool and the user's own rules,
        // hooks and plugins in place. Sign-in keeps working in safe mode.
        if agent == Agent::Claude {
            for name in ["CLAUDE_CODE_SAFE_MODE", "CLAUDE_CODE_DISABLE_ADVISOR_TOOL"] {
                target.env.insert(name.into(), Some("1".into()));
            }
        }
        Ok(target)
    }
}

fn code(error: &Error) -> &'static str {
    match error {
        Error::Cancelled => "cancelled",
        Error::Timeout(_) => "timeout",
        Error::Invalid(_) | Error::UnknownRuntime(_) | Error::UnsupportedOption { .. } => "invalid",
        Error::Unavailable(_) => "unavailable",
        Error::RuntimeFailure { failure, .. } => match failure {
            FailureClass::Auth => "auth",
            FailureClass::Quota | FailureClass::RateLimited | FailureClass::Billing => "quota",
            _ => "agent",
        },
        _ => "agent",
    }
}

async fn discover(pool: &Pool) -> oar::Result<Value> {
    let env: Environment = std::env::vars().map(|(k, v)| (k, Some(v))).collect();
    let search = SearchPath::new(&env);
    let mut agents = Vec::new();
    for agent in AGENTS {
        let Some(executable) = search.find(agent) else {
            continue;
        };
        let version = pool
            .version(&executable, &Environment::new(), Duration::from_secs(10))
            .await?;
        agents.push(json!({"agent": agent.id(), "executable": executable, "version": version}));
    }
    if let Some((executable, version)) = Pi::find().await? {
        agents.push(json!({"agent": "pi", "executable": executable, "version": version}));
    }
    Ok(json!({ "agents": agents }))
}

/// The pool watches the flag, and Pi sessions the token.
#[derive(Clone, Default)]
struct Cancel {
    flag: Arc<AtomicBool>,
    token: CancellationToken,
}

impl Cancel {
    fn cancel(&self) {
        self.flag.store(true, Ordering::Release);
        self.token.cancel();
    }
}

async fn run(pool: &Pool, op: Op, cancel: Cancel) -> oar::Result<Value> {
    match op {
        Op::Discover => discover(pool).await,
        Op::Status { connection } => {
            if let Some(pi) = connection.pi()? {
                let signed_in = !pi.models().await?.is_empty();
                return Ok(json!({"version": pi.version().await?, "signed_in": signed_in}));
            }
            let seen = pool.inspect(&connection.target()?).await?;
            let signed_in = match seen.login {
                Login::Ready => Some(true),
                Login::NeedsLogin => Some(false),
                Login::Unknown => None,
            };
            Ok(json!({"version": seen.version, "signed_in": signed_in}))
        }
        Op::Models { connection } => {
            if let Some(pi) = connection.pi()? {
                return Ok(json!({"models": pi.models().await?}));
            }
            Ok(json!({"models": pool.models(&connection.target()?).await?}))
        }
        Op::Complete {
            connection,
            instructions,
            text,
            model,
            effort,
        } => {
            if let Some(pi) = connection.pi()? {
                let answer = pi
                    .complete(instructions, text, model, effort, cancel.token, TIMEOUT)
                    .await?;
                return Ok(json!({ "text": answer }));
            }
            let target = connection.target()?;
            let prompt = Prompt {
                text: &text,
                instructions: &instructions,
                model: model.as_deref(),
                effort: effort.as_deref(),
            };
            let answer = pool
                .complete(&target, prompt, cancel.flag, |_| {}, |_| {})
                .await?;
            Ok(json!({ "text": answer }))
        }
        Op::Cancel { .. } => unreachable!("handled by the reader"),
    }
}

type Running = Arc<Mutex<HashMap<u64, Cancel>>>;

#[tokio::main]
async fn main() -> std::io::Result<()> {
    let pool = Pool::new(PoolOptions {
        client_name: "aimpact-kit".into(),
        client_version: env!("CARGO_PKG_VERSION").into(),
        timeout: TIMEOUT,
        ..Default::default()
    });
    let (out, mut lines) = mpsc::unbounded_channel::<Value>();
    let writer = tokio::spawn(async move {
        let mut stdout = tokio::io::stdout();
        while let Some(value) = lines.recv().await {
            let line = format!("{value}\n");
            if stdout.write_all(line.as_bytes()).await.is_err() || stdout.flush().await.is_err() {
                break;
            }
        }
    });

    let running = Running::default();
    let mut input = BufReader::new(tokio::io::stdin()).lines();
    while let Some(line) = input.next_line().await? {
        let parsed = serde_json::from_str::<Value>(&line).ok().and_then(|mut v| {
            let id = v.as_object_mut()?.remove("id")?.as_u64()?;
            Some((id, serde_json::from_value::<Op>(v)))
        });
        let (id, op) = match parsed {
            Some((id, Ok(op))) => (id, op),
            Some((id, Err(e))) => {
                let error = json!({"code": "invalid", "message": e.to_string()});
                let _ = out.send(json!({"id": id, "error": error}));
                continue;
            }
            // Without an id no caller could match the reply.
            None => {
                eprintln!("ignored a request without a numeric id");
                continue;
            }
        };
        if let Op::Cancel { target } = op {
            if let Some(cancel) = running.lock().unwrap().get(&target) {
                cancel.cancel();
            }
            let _ = out.send(json!({"id": id, "result": {}}));
            continue;
        }
        let cancel = Cancel::default();
        running.lock().unwrap().insert(id, cancel.clone());
        let (pool, out, running) = (pool.clone(), out.clone(), running.clone());
        tokio::spawn(async move {
            let reply = match run(&pool, op, cancel).await {
                Ok(result) => json!({"id": id, "result": result}),
                Err(e) => json!({
                    "id": id, "error": {"code": code(&e), "message": e.to_string()}
                }),
            };
            running.lock().unwrap().remove(&id);
            let _ = out.send(reply);
        });
    }

    for cancel in running.lock().unwrap().values() {
        cancel.cancel();
    }
    pool.shutdown(Duration::from_secs(5)).await;
    drop(out);
    let _ = tokio::time::timeout(Duration::from_secs(1), writer).await;
    Ok(())
}
