package main

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/nsgo-dev/nsgo/core"

	"github.com/aimpact-client/aimpact-kit/app/locales"
	"github.com/aimpact-client/aimpact-kit/models"
)

// provider is a service Pi takes a key for, under Pi's own name for it.
type provider struct{ id, name string }

// providers are those of Pi 1.12.0 that need a key and nothing else. Pi has no
// command that lists them; TestOfficialPi checks these against the newest Pi.
// Azure, Bedrock, Vertex AI and Cloudflare also need a region or an account.
var providers = slices.Concat(commonProviders, otherProviders)

var commonProviders = []provider{
	{"deepseek", "DeepSeek"},
	{"openai", "OpenAI"},
	{"anthropic", "Anthropic Claude"},
	{"google", "Google Gemini"},
	{"openrouter", "OpenRouter"},
	{"moonshotai", "Moonshot Kimi"},
	{"moonshotai-cn", "Moonshot Kimi（中國）"},
	{"minimax", "MiniMax"},
	{"minimax-cn", "MiniMax（中國）"},
}

var otherProviders = []provider{
	{"ant-ling", "Ant Ling"},
	{"baseten", "Baseten"},
	{"cerebras", "Cerebras"},
	{"fireworks", "Fireworks"},
	{"groq", "Groq"},
	{"huggingface", "Hugging Face"},
	{"kimi-coding", "Kimi For Coding"},
	{"meta", "Meta"},
	{"mistral", "Mistral"},
	{"nvidia", "NVIDIA NIM"},
	{"opencode", "OpenCode Zen"},
	{"opencode-go", "OpenCode Go"},
	{"qwen-token-plan", "Qwen Token Plan Team"},
	{"qwen-token-plan-cn", "Qwen Token Plan Team（中國）"},
	{"qwen-token-plan-individual", "Qwen Token Plan Individual"},
	{"qwen-token-plan-individual-cn", "Qwen Token Plan Individual（中國）"},
	{"radius", "Radius"},
	{"together", "Together AI"},
	{"vercel-ai-gateway", "Vercel AI Gateway"},
	{"xai", "xAI Grok"},
	{"xiaomi", "Xiaomi MiMo"},
	{"xiaomi-token-plan-ams", "Xiaomi MiMo Token Plan（阿姆斯特丹）"},
	{"xiaomi-token-plan-cn", "Xiaomi MiMo Token Plan（中國）"},
	{"xiaomi-token-plan-sgp", "Xiaomi MiMo Token Plan（新加坡）"},
	{"zai", "Z.ai Coding Plan"},
	{"zai-coding-cn", "智譜 Coding Plan（中國）"},
}

const (
	agentPi     = "pi"
	agentCodex  = "codex"
	agentClaude = "claude"
)

func agentName(agent string) string {
	switch agent {
	case agentCodex:
		return "Codex"
	case agentClaude:
		return "Claude Code"
	}
	return "Pi"
}

// aiChoice is the source in use, saved once a trial prompt went through it. The
// key itself is in the system's secure store.
type aiChoice struct {
	Agent    string `json:"agent"`
	Provider string `json:"provider,omitempty"` // empty for a CLI as the user has it
	Model    string `json:"model,omitempty"`    // empty for the CLI's default
	// ModelName is what the service calls Model, to show without asking it.
	ModelName string `json:"model_name,omitempty"`
}

func (c aiChoice) name() string {
	if c.Provider != "" {
		return providerName(c.Provider)
	}
	return agentName(c.Agent)
}

func providerName(id string) string {
	for _, p := range providers {
		if p.id == id {
			return p.name
		}
	}
	return id
}

// service is who receives the mail. Pi names its models service/model, and
// without one it could be any service, so it is empty until one is chosen.
func (c aiChoice) service() string {
	if c.Agent != agentPi {
		return agentName(c.Agent)
	}
	id, _, _ := strings.Cut(c.Model, "/")
	return providerName(cmp.Or(c.Provider, id))
}

func secretAccount(provider string) string { return "ai-key/" + provider }

type task string

const (
	taskNone    task = ""
	taskPrepare task = "prepare" // read a source's models
	taskSignIn  task = "signin"
	taskTest    task = "test"
)

type problem string

const (
	problemNone    problem = ""
	problemStart   problem = "start"
	problemPi      problem = "pi"
	problemSignIn  problem = "signin" // the CLI has no account yet
	problemSecrets problem = "secrets"
	problemOther   problem = "other"
)

func (p problem) text(cx *core.Scope) string {
	switch p {
	case problemStart:
		return locales.AiStartFailed(cx)
	case problemPi:
		return locales.AiPiFailed(cx)
	case problemSecrets:
		return locales.ErrorSecrets(cx)
	case "auth":
		return locales.ErrorAuth(cx)
	case "quota":
		return locales.ErrorQuota(cx)
	case "timeout":
		return locales.ErrorTimeout(cx)
	case "unavailable":
		return locales.ErrorUnavailable(cx)
	}
	return locales.ErrorOther(cx)
}

// failure is what went wrong, with the technical words for whoever helps.
type failure struct {
	problem problem
	detail  string
}

var errSecrets = errors.New("secure store")

func failureOf(err error) failure {
	if e, ok := errors.AsType[*models.Error](err); ok {
		return failure{problem(e.Code), e.Message}
	}
	if errors.Is(err, errSecrets) {
		return failure{problemSecrets, err.Error()}
	}
	return failure{problemOther, err.Error()}
}

// piState is the app's own Pi and its installation.
type piState struct {
	Version, Executable string
	Latest              string // empty until asked
	Installing          bool
	Percent             int // -1 while the size is unknown or Pi is being checked
}

// aiState is the source in use and the setup of another. Its work runs off the
// graph's goroutine and comes back through Post.
type aiState struct {
	app   *core.Scope
	ctx   context.Context
	open  func() (*engine, error)
	saved func()

	engine *core.Signal[*engine] // nil until it started
	fail   *core.Signal[failure]
	clis   *core.Signal[[]models.Installed]
	pi     *core.Signal[piState]
	choice *core.Persisted[aiChoice]

	editing *core.Signal[bool]
	// draft is the source being set up; its agent is empty until one is picked.
	draft  *core.Signal[aiChoice]
	key    *core.Signal[string]
	models *core.Signal[[]models.Model] // nil until read
	busy   *core.Signal[task]
	cancel context.CancelFunc // stops the task that busy names
	run    int                // counts tasks, so a stopped one's answer is dropped
}

func newAIState(app *core.Scope, open func() (*engine, error), saved func()) *aiState {
	a := &aiState{app: app, ctx: app.Context(), open: open, saved: saved,
		engine:  core.NewSignal[*engine](app, nil),
		fail:    core.NewSignal(app, failure{}),
		clis:    core.NewSignalFunc[[]models.Installed](app, nil, nil),
		pi:      core.NewSignal(app, piState{}),
		choice:  core.NewPersisted(app, "ai", aiChoice{}, core.PersistOptions{}),
		editing: core.NewSignal(app, false),
		draft:   core.NewSignal(app, newKeyDraft()),
		key:     core.NewSignal(app, ""),
		models:  core.NewSignalFunc[[]models.Model](app, nil, nil),
		busy:    core.NewSignal(app, taskNone),
		cancel:  func() {},
	}
	app.Cleanup(func() {
		if e := a.engine.GetUntracked(); e != nil {
			e.close()
		}
	})
	a.start()
	return a
}

func newKeyDraft() aiChoice { return aiChoice{Agent: agentPi, Provider: providers[0].id} }

func (a *aiState) connected() bool { return a.choice.Get().Agent != "" }

// start opens the engine, then looks for Pi and the CLIs on this computer.
func (a *aiState) start() {
	a.fail.Set(failure{})
	go func() {
		e, err := a.open()
		if err != nil {
			a.app.Post(func() { a.fail.Set(failure{problemStart, err.Error()}) })
			return
		}
		version, executable, err := e.pi.Current()
		if err != nil {
			e.close()
			a.app.Post(func() { a.fail.Set(failure{problemStart, err.Error()}) })
			return
		}
		// A search that fails only hides the CLIs; a key still works.
		found, _ := e.agents.Discover(a.ctx)
		if a.app.Disposed() {
			e.close()
			return
		}
		a.app.Post(func() {
			a.pi.Set(piState{Version: version, Executable: executable})
			a.clis.Set(found)
			a.engine.Set(e)
			if version != "" {
				a.checkPiUpdate(e)
			}
		})
	}()
}

// checkPiUpdate asks for the newest Pi. Without an answer the version shows
// alone, as nothing is wrong with it.
func (a *aiState) checkPiUpdate(e *engine) {
	go func() {
		latest, err := e.pi.Latest(a.ctx)
		if err != nil {
			return
		}
		a.app.Post(func() { a.pi.Update(func(p piState) piState { p.Latest = latest; return p }) })
	}()
}

// installPi installs or updates the app's Pi. It belongs to the app, so it goes
// on while the owner is on another page.
func (a *aiState) installPi() {
	e := a.engine.GetUntracked()
	if e == nil || a.pi.GetUntracked().Installing {
		return
	}
	a.fail.Set(failure{})
	a.pi.Update(func(p piState) piState { p.Installing, p.Percent = true, -1; return p })
	go func() {
		latest, err := e.pi.Latest(a.ctx)
		if err == nil {
			last := -1
			err = e.pi.Install(a.ctx, latest, func(done, total int64) {
				percent := -1
				if total > 0 && done < total {
					percent = int(done * 100 / total)
				}
				if percent == last {
					return
				}
				last = percent
				a.app.Post(func() { a.pi.Update(func(p piState) piState { p.Percent = percent; return p }) })
			})
		}
		var version, executable string
		if err == nil {
			version, executable, err = e.pi.Current()
		}
		a.app.Post(func() {
			if err != nil {
				a.pi.Update(func(p piState) piState { p.Installing = false; return p })
				a.fail.Set(failure{problemPi, err.Error()})
				return
			}
			a.pi.Set(piState{Version: version, Executable: executable, Latest: latest})
		})
	}()
}

// do runs work off the graph and then its result on it, one task at a time.
func (a *aiState) do(t task, work func(ctx context.Context) (func(), error)) {
	a.cancel()
	ctx, cancel := context.WithCancel(a.ctx)
	a.cancel = cancel
	a.run++
	run := a.run
	a.busy.Set(t)
	a.fail.Set(failure{})
	go func() {
		defer cancel()
		done, err := work(ctx)
		a.app.Post(func() {
			if run != a.run {
				return
			}
			a.busy.Set(taskNone)
			if err != nil {
				a.fail.Set(failureOf(err))
				return
			}
			done()
		})
	}()
}

func (a *aiState) stop() {
	a.cancel()
	a.run++
	a.busy.Set(taskNone)
	a.fail.Set(failure{})
}

// edit opens the setup on the source in use.
func (a *aiState) edit() {
	a.stop()
	a.key.Set("")
	a.models.Set(nil)
	a.draft.Set(newKeyDraft())
	if c := a.choice.GetUntracked(); c.Agent != "" {
		a.draft.Set(c)
	}
	a.editing.Set(true)
	a.prepareCLI()
}

func (a *aiState) closeEdit() {
	a.stop()
	a.key.Set("")
	a.editing.Set(false)
}

// pick turns the setup to another source. A key belongs to the service it was
// pasted for, so it must not go to the next.
func (a *aiState) pick(c aiChoice) {
	a.stop()
	a.key.Set("")
	a.models.Set(nil)
	a.draft.Set(c)
	a.prepareCLI()
}

// back returns to the key from the choice of a model.
func (a *aiState) back() {
	a.stop()
	a.models.Set(nil)
}

// connection makes a source's connection. It reads the secure store and writes
// Pi's settings, so it runs off the graph.
func (a *aiState) connection(e *engine, pi piState, clis []models.Installed, c aiChoice, key string) (models.Connection, error) {
	if c.Provider == "" {
		i := slices.IndexFunc(clis, func(cli models.Installed) bool { return cli.Agent == c.Agent })
		if i < 0 {
			return models.Connection{}, &models.Error{Code: "unavailable", Message: agentName(c.Agent) + " is not installed"}
		}
		return models.Native(clis[i]), nil
	}
	if key == "" {
		stored, ok, err := a.app.Secrets().Get(secretAccount(c.Provider))
		if err != nil {
			return models.Connection{}, errors.Join(errSecrets, err)
		}
		if !ok {
			return models.Connection{}, &models.Error{Code: "auth", Message: "no key is stored"}
		}
		key = stored
	}
	return models.PiKey(models.Installed{Agent: agentPi, Executable: pi.Executable, Version: pi.Version}, e.providerHome(c.Provider), c.Provider, key)
}

// prepareCLI reads a CLI's account and models, when one is picked. The user's
// own Pi first has to pass the check the app's Pi passed when installed.
func (a *aiState) prepareCLI() {
	if c := a.draft.GetUntracked(); c.Provider == "" {
		a.prepare()
	}
}

func (a *aiState) prepare() {
	e, pi, clis, c, key := a.engine.GetUntracked(), a.pi.GetUntracked(), a.clis.GetUntracked(), a.draft.GetUntracked(), a.key.GetUntracked()
	a.do(taskPrepare, func(ctx context.Context) (func(), error) {
		conn, err := a.connection(e, pi, clis, c, key)
		if err != nil {
			return nil, err
		}
		if c.Provider == "" {
			if c.Agent == agentPi {
				if err := e.agents.CheckPi(ctx, conn.Executable); err != nil {
					return nil, err
				}
			}
			status, err := e.agents.Status(ctx, conn)
			if err != nil {
				return nil, err
			}
			if status.SignedIn != nil && !*status.SignedIn {
				return func() { a.fail.Set(failure{problem: problemSignIn}) }, nil
			}
		}
		list, err := e.agents.Models(ctx, conn)
		if err != nil {
			return nil, err
		}
		return func() {
			if !slices.ContainsFunc(list, func(m models.Model) bool { return m.ID == c.Model }) {
				a.draft.Update(func(c aiChoice) aiChoice { c.Model = ""; return c })
			}
			// Claude Code lists none, which is not the same as not having asked.
			a.models.Set(append([]models.Model{}, list...))
		}, nil
	})
}

func (a *aiState) signIn() {
	e, pi, clis, c := a.engine.GetUntracked(), a.pi.GetUntracked(), a.clis.GetUntracked(), a.draft.GetUntracked()
	a.do(taskSignIn, func(ctx context.Context) (func(), error) {
		conn, err := a.connection(e, pi, clis, c, "")
		if err != nil {
			return nil, err
		}
		if err := e.signIn(ctx, conn); err != nil {
			return nil, err
		}
		return a.prepare, nil
	})
}

// test sends one short prompt, and only a source that answers it is saved.
func (a *aiState) test() {
	e, pi, clis, c, key := a.engine.GetUntracked(), a.pi.GetUntracked(), a.clis.GetUntracked(), a.draft.GetUntracked(), a.key.GetUntracked()
	c.ModelName = ""
	for _, m := range a.models.GetUntracked() {
		if m.ID == c.Model {
			c.ModelName = cmp.Or(m.Name, m.ID)
		}
	}
	secrets := a.app.Secrets()
	a.do(taskTest, func(ctx context.Context) (func(), error) {
		conn, err := a.connection(e, pi, clis, c, key)
		if err != nil {
			return nil, err
		}
		if _, err := e.agents.Complete(ctx, conn, models.Prompt{Instructions: "Answer with one word.", Text: "Say OK.", Model: c.Model}); err != nil {
			return nil, err
		}
		if c.Provider != "" && key != "" && ctx.Err() == nil {
			if err := secrets.Set(secretAccount(c.Provider), key); err != nil {
				return nil, errors.Join(errSecrets, err)
			}
		}
		return func() {
			if err := a.choice.Set(c); err != nil {
				a.fail.Set(failureOf(err))
				return
			}
			a.closeEdit()
			a.saved()
		}, nil
	})
}
