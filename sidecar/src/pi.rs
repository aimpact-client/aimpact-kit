//! Pi, which `oar::local` does not cover. Its own switches remove every tool,
//! and keep the user's extensions, skills and rules out of our prompts.

use oar::{
    Environment, Error, FailureClass, Installation, InterruptedBy, ListModelsResult,
    PiRuntimeOptions, ProbeOptions, PromptRun, PromptRunOptions, QueryOptions, Runtime,
    SessionOptions, TurnOutcome, create_pi_runtime, local::SearchPath,
    runtimes::failure_from_status,
};
use serde_json::{Value, json};
use std::{path::PathBuf, time::Duration};
use tokio_util::sync::CancellationToken;

const SWITCHES: [&str; 6] = [
    "--no-tools",
    "--no-extensions",
    "--no-skills",
    "--no-prompt-templates",
    "--no-context-files",
    // Customer mail must not stay behind in Pi's session files.
    "--no-session",
];

pub struct Pi {
    runtime: Runtime,
    env: Environment,
}

impl Pi {
    pub fn new(executable: PathBuf, env: Environment) -> oar::Result<Self> {
        let runtime = create_pi_runtime(PiRuntimeOptions {
            args: SWITCHES.map(String::from).into(),
            project_trusted: false,
            ..PiRuntimeOptions::cli(executable)
        })?;
        Ok(Self {
            runtime,
            env: with_path(env),
        })
    }

    /// The `pi` on this computer, if any.
    pub async fn find() -> oar::Result<Option<(PathBuf, Option<String>)>> {
        let found = Self::new("pi".into(), Environment::new())?.probe().await?;
        Ok(match &found {
            Installation::NotFound => None,
            _ => Some((found.command()?.to_owned(), found.version().map(Into::into))),
        })
    }

    async fn probe(&self) -> oar::Result<Installation> {
        let options = ProbeOptions {
            env: self.env.clone(),
            timeout: None,
        };
        self.runtime.probe(&options).await
    }

    pub async fn version(&self) -> oar::Result<Option<String>> {
        Ok(self.probe().await?.version().map(Into::into))
    }

    /// The models of the providers that have a key or a sign-in.
    pub async fn models(&self) -> oar::Result<Vec<Value>> {
        let cwd = tempfile::tempdir()?;
        let options = QueryOptions {
            cwd: cwd.path().into(),
            env: self.env.clone(),
            ..Default::default()
        };
        match self
            .runtime
            .list_models(&self.probe().await?, &options)
            .await?
        {
            ListModelsResult::Ok { models } => Ok(models
                .iter()
                .map(|m| {
                    json!({
                        "id": m.id, "name": m.label(),
                        "efforts": m.effort_levels, "defaultEffort": m.default_effort,
                    })
                })
                .collect()),
            ListModelsResult::Unauthenticated { .. } => Ok(vec![]),
            ListModelsResult::Unsupported { reason, .. } => Err(Error::Unavailable(reason)),
        }
    }

    pub async fn complete(
        &self,
        instructions: String,
        text: String,
        model: Option<String>,
        effort: Option<String>,
        cancel: CancellationToken,
        timeout: Duration,
    ) -> oar::Result<String> {
        let cwd = tempfile::tempdir()?;
        let mut options = SessionOptions::new(cwd.path());
        options.env = self.env.clone();
        options.system_prompt = Some(instructions);
        options.model = model;
        options.effort = effort;
        let session = self.runtime.open(options).await?;
        let run = session
            .run(
                text,
                PromptRunOptions {
                    timeout: Some(timeout),
                    signal: Some(cancel),
                },
            )
            .await;
        session.dispose().await?;
        match run? {
            PromptRun::Ended {
                outcome: TurnOutcome::Completed { .. },
                text,
                ..
            } => Ok(text),
            PromptRun::Ended {
                outcome:
                    TurnOutcome::Failed {
                        failure, reason, ..
                    },
                ..
            } => Err(Error::runtime_failure(classify(failure, &reason), reason)),
            PromptRun::Ended { .. }
            | PromptRun::Interrupted {
                by: InterruptedBy::Signal,
                ..
            } => Err(Error::Cancelled),
            PromptRun::Interrupted { .. } => Err(Error::Timeout("Pi".into())),
            PromptRun::Rejected { code, reason, .. } => Err(Error::Rejected { code, reason }),
            PromptRun::Handled { .. } => Err(Error::Protocol("Pi ran no turn".into())),
        }
    }
}

/// Pi reports a refused request as "401: …". oar-rs only knows "401 …", so it
/// calls the failure unknown. Remove this once oar-rs reads the colon.
fn classify(failure: FailureClass, reason: &str) -> FailureClass {
    let status = reason.split_once(':').and_then(|(s, _)| s.parse().ok());
    match (failure, status) {
        (FailureClass::Unknown, Some(status)) => failure_from_status(status),
        _ => failure,
    }
}

/// An app started from the desktop has a bare PATH. Pi may be a script that
/// needs the Node.js next to it.
fn with_path(mut env: Environment) -> Environment {
    let own: Environment = std::env::vars().map(|(k, v)| (k, Some(v))).collect();
    let path = SearchPath::new(&own).child_path();
    env.insert("PATH".into(), Some(path.to_string_lossy().into_owned()));
    env.insert("PI_OFFLINE".into(), Some("1".into()));
    env
}
