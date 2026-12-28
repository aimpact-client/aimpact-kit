package main

import (
	"strconv"
	"time"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/icons/lucide"
	"github.com/nsgo-dev/nsgo/ui"

	"github.com/aimpact-client/aimpact-kit/app/locales"
)

// thread is a customer's conversation with what the AI made of it.
type thread struct {
	ID       string
	From     string
	ReplyTo  string // where a reply goes, which may differ from the sender
	Subject  string
	Intent   string
	Need     string // the request in a few words
	Mood     mood
	Received time.Time
	Body     string
	Replies  []reply // none when the AI is not sure
	Drafted  bool    // a draft waits in Gmail
}

// reply is a direction the owner can take, and the answer written for it.
type reply struct{ Direction, Draft string }

type mood int

const (
	calm mood = iota
	urgent
	upset
)

func (m mood) badge(cx *core.Scope) core.Node {
	switch m {
	case urgent:
		return ui.Badge{Variant: ui.BadgeWarn, Text: locales.MoodUrgent(cx)}
	case upset:
		return ui.Badge{Variant: ui.BadgeDanger, Text: locales.MoodUpset(cx)}
	}
	return ui.Badge{Text: locales.MoodCalm(cx)}
}

// filter picks threads by what they need from the owner.
type filter string

const (
	filterAll     filter = "all"
	filterWaiting filter = "waiting"
	filterDrafted filter = "drafted"
	filterOverdue filter = "overdue"
)

var filters = []filter{filterAll, filterWaiting, filterDrafted, filterOverdue}

func (f filter) name(cx *core.Scope) string {
	switch f {
	case filterWaiting:
		return locales.TodayWaiting(cx)
	case filterDrafted:
		return locales.TodayDrafted(cx)
	case filterOverdue:
		return locales.TodayOverdue(cx)
	}
	return locales.FilterAll(cx)
}

func (f filter) has(t thread, now time.Time) bool {
	switch f {
	case filterWaiting:
		return !t.Drafted
	case filterDrafted:
		return t.Drafted
	case filterOverdue:
		return !t.Drafted && now.Sub(t.Received) > 24*time.Hour
	}
	return true
}

// desk is the customer mail and where the owner is in it.
type desk struct {
	app       *core.Scope
	demo      bool
	connected bool // there is mail to show
	threads   []thread
	filter    *core.Signal[filter]
	selected  *ui.Selection
	// direction and edits are by thread, so going back to one finds it as it
	// was left.
	direction *core.Signal[map[string]int]
	edits     *core.Signal[map[draftKey]string]
}

type draftKey struct {
	thread string
	reply  int
}

func newDesk(app *core.Scope, demo bool) *desk {
	d := &desk{app: app, demo: demo, connected: demo,
		filter:    core.NewSignal(app, filterAll),
		selected:  ui.NewSelection(app, false),
		direction: core.NewSignalFunc(app, map[string]int{}, nil),
		edits:     core.NewSignalFunc(app, map[draftKey]string{}, nil),
	}
	if demo {
		d.threads = demoThreads(app.Now())
	}
	return d
}

func (d *desk) count(f filter) int { return len(d.shown(f)) }

func (d *desk) shown(f filter) []thread {
	now := d.app.Now()
	var out []thread
	for _, t := range d.threads {
		if f.has(t, now) {
			out = append(out, t)
		}
	}
	return out
}

// with is m with k set to v, as a signal needs a new map to notice.
func with[K comparable, V any](m map[K]V, k K, v V) map[K]V {
	out := make(map[K]V, len(m)+1)
	for key, value := range m {
		out[key] = value
	}
	out[k] = v
	return out
}

func (d *desk) view(cx *core.Scope, copied func()) core.Node {
	if !d.connected {
		return emptyState{icon: lucide.Mail, title: locales.MailDisconnected(cx), detail: locales.MailDisconnectedDetail(cx)}
	}
	var chips []core.Node
	for _, f := range filters {
		chips = append(chips, ui.ToggleButton{TestID: "filter-" + string(f),
			TextFunc: func() string { return f.name(cx) + " " + strconv.Itoa(d.count(f)) },
			On:       func() bool { return d.filter.Get() == f }, OnChange: func(bool) { d.filter.Set(f) }})
	}
	shown := core.NewMemoFunc(cx, func() []thread { return d.shown(d.filter.Get()) },
		func(a, b []thread) bool { return sameThreads(a, b) })
	current := core.NewMemo(cx, func() string {
		for _, t := range shown.Get() {
			if d.selected.Has(t.ID) {
				return t.ID
			}
		}
		return ""
	})
	list := ui.List{TestID: "threads", Label: locales.MailList(cx), Selection: d.selected, TapSelects: true,
		Count:    func() int { return len(shown.Get()) },
		Key:      func(i int) any { return shown.Get()[i].ID },
		RowLabel: func(i int) string { return shown.Get()[i].From + " " + shown.Get()[i].Need },
		Row: func(cx *core.Scope, r core.ListRow) core.Node {
			return threadRow{item: func() thread {
				if i := r.Index(); i < len(shown.Get()) {
					return shown.Get()[i]
				}
				return thread{}
			}, now: d.app.Now}
		},
		Empty: emptyState{icon: lucide.Inbox, title: locales.MailEmpty(cx)},
		Style: ui.FillRest}
	detail := core.Dynamic(func(cx *core.Scope) core.Node {
		id := current.Get()
		for _, t := range d.threads {
			if t.ID == id {
				return d.detail(cx, t, copied)
			}
		}
		return emptyState{icon: lucide.MessagesSquare, title: locales.MailPick(cx)}
	})
	return core.View{Style: ui.FillRest, Children: []core.Node{
		core.View{Style: core.Style{Padding: core.Symmetric(10, 16)}, Children: []core.Node{
			ui.ToggleGroup{Label: locales.MailList(cx), Children: chips, Style: core.Style{AlignSelf: core.AlignStart}},
		}},
		ui.ResizablePanelGroup{Axis: base.Horizontal, HandleLabel: locales.ResizeList(cx), Style: ui.FillRest, Panels: []base.ResizablePanel{
			{Size: func() core.Points { return 300 }, MinSize: 240, MaxSize: 460, Children: []core.Node{list}},
			{MinSize: 340, Children: []core.Node{detail}},
		}},
	}}
}

func sameThreads(a, b []thread) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID {
			return false
		}
	}
	return true
}

// threadRow is a thread in the list: who, what they need, and how they feel.
type threadRow struct {
	item func() thread
	now  func() time.Time
}

func (r threadRow) Render(cx *core.Scope) core.Node {
	colors := ui.ColorsOf(cx)
	return core.View{Style: core.Style{Gap: 4, Padding: core.Symmetric(8, 4), FlexGrow: 1, MinWidth: core.Pt(0)}, Children: []core.Node{
		core.View{Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 8}, Children: []core.Node{
			ui.Cell{Child: core.Text{ContentFunc: func() string { return r.item().From }, MaxLines: 1, Style: ui.TypeLabel}},
			ui.Textf(func() string { return ago(cx, r.now().Sub(r.item().Received)) }, 12, ui.Regular, colors.Muted),
		}},
		core.Text{ContentFunc: func() string { return r.item().Need }, MaxLines: 1, Style: ui.TypeBody},
		core.Dynamic(func(cx *core.Scope) core.Node {
			t := r.item()
			badges := []core.Node{ui.Badge{Variant: ui.BadgeAccent, Text: t.Intent}, t.Mood.badge(cx)}
			if t.Drafted {
				badges = append(badges, ui.Badge{Variant: ui.BadgeSuccess, Text: locales.TodayDrafted(cx)})
			}
			return core.View{Style: core.Style{Direction: core.Row, Gap: 6}, Children: badges}
		}),
	}}
}

// detail is a thread to answer: the mail, the directions to choose from, and
// the reply to check.
func (d *desk) detail(cx *core.Scope, t thread, copied func()) core.Node {
	colors := ui.ColorsOf(cx)
	chosen := func() int {
		if i, ok := d.direction.Get()[t.ID]; ok {
			return i
		}
		return -1
	}
	children := []core.Node{
		core.View{Style: core.Style{Gap: 6}, Children: []core.Node{
			core.Text{TestID: "subject", Content: t.Subject, Role: core.RoleHeader, Style: ui.TypeHeading},
			row(ui.Text(t.From, 13, ui.Medium, colors.Text), ui.Badge{Variant: ui.BadgeAccent, Text: t.Intent}, t.Mood.badge(cx)),
		}},
		card(cx, core.Text{Content: t.Body, Selectable: core.SelectableOn, Style: core.Style{FontSize: 14, LineHeight: 22}}),
	}
	switch {
	case t.Drafted:
		children = append(children, note(cx, lucide.CircleCheck, colors.Up, locales.MailSaved(cx)))
	case len(t.Replies) == 0:
		children = append(children, note(cx, lucide.Info, colors.Warn, locales.MailNoDraft(cx)))
	default:
		var options []core.Node
		for i, r := range t.Replies {
			options = append(options, ui.ToggleButton{Text: r.Direction, On: func() bool { return chosen() == i },
				OnChange: func(bool) { d.direction.Set(with(d.direction.GetUntracked(), t.ID, i)) }})
		}
		children = append(children,
			core.View{Style: core.Style{Gap: 8}, Children: []core.Node{
				ui.Text(locales.MailDirections(cx), 13, ui.Medium, colors.Text),
				ui.ToggleGroup{TestID: "directions", Label: locales.MailDirections(cx), Children: options, Style: core.Style{AlignSelf: core.AlignStart, Wrap: core.Wrap}},
			}},
			core.Dynamic(func(cx *core.Scope) core.Node {
				i := chosen()
				if i < 0 {
					return ui.Text(locales.MailPickDirection(cx), 13, ui.Regular, colors.Muted)
				}
				return d.draft(cx, t, i, copied)
			}))
	}
	return core.Scroll{Style: ui.FillRest, Children: []core.Node{
		core.View{Style: core.Style{Padding: core.All(20), Gap: 16}, Children: children},
	}}
}

func (d *desk) draft(cx *core.Scope, t thread, i int, copied func()) core.Node {
	colors := ui.ColorsOf(cx)
	key := draftKey{t.ID, i}
	text := func() string {
		if edited, ok := d.edits.Get()[key]; ok {
			return edited
		}
		return t.Replies[i].Draft
	}
	return core.View{Style: core.Style{Gap: 8}, Children: []core.Node{
		ui.Text(locales.MailDraft(cx), 13, ui.Medium, colors.Text),
		ui.Input{TestID: "draft", Label: locales.MailDraft(cx), Multiline: true, Value: text,
			OnChange: func(v string) { d.edits.Set(with(d.edits.GetUntracked(), key, v)) },
			Style:    core.Style{MinHeight: core.Pt(150), FontSize: 14, LineHeight: 22}},
		ui.Text(locales.MailReplyTo(cx, t.ReplyTo), 12, ui.Regular, colors.Muted),
		row(
			// The only mail so far is made up, so there is no draft to save.
			ui.Button{TestID: "save-draft", Text: locales.MailSave(cx), Disabled: func() bool { return true }},
			ui.Button{TestID: "copy-draft", Variant: ui.ButtonSecondary, Icon: lucide.Copy, Text: locales.MailCopy(cx), OnPress: func() {
				cx.SetClipboard(text())
				copied()
			}},
			ui.Text(locales.MailSaveDemo(cx), 12, ui.Regular, colors.Muted),
		),
	}}
}

func card(cx *core.Scope, children ...core.Node) core.Node {
	colors := ui.ColorsOf(cx)
	return core.View{Style: core.Style{Padding: core.All(16), Gap: 12, CornerRadius: 10, BorderWidth: 1},
		StyleFunc: func() core.Style { return core.Style{Background: colors.Raised(), BorderColor: colors.Border()} },
		Children:  children}
}

// note is a line about the state of things, beside its icon.
func note(cx *core.Scope, icon func() *core.SVG, tint func() core.Color, text string) core.Node {
	return core.View{Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 8}, Children: []core.Node{
		ui.Icon(icon, 16, tint),
		ui.Cell{Child: core.Text{Content: text, Style: ui.TypeBody}},
	}}
}

// emptyState fills a pane that has nothing to show, and says why.
type emptyState struct {
	icon          func() *core.SVG
	title, detail string
}

func (e emptyState) Render(cx *core.Scope) core.Node {
	colors := ui.ColorsOf(cx)
	children := []core.Node{ui.Icon(e.icon, 28, colors.Faint), ui.Text(e.title, 15, ui.Semibold, colors.Text)}
	if e.detail != "" {
		detail := ui.Text(e.detail, 13, ui.Regular, colors.Muted)
		detail.Style.TextAlign = core.TextAlignCenter
		children = append(children, detail)
	}
	return core.View{Style: ui.FillRest.Merge(core.Style{AlignItems: core.AlignCenter, JustifyContent: core.JustifyCenter, Gap: 8, Padding: core.All(24)}), Children: children}
}

func ago(cx *core.Scope, d time.Duration) string {
	switch {
	case d < time.Hour:
		return locales.MinutesAgo(cx, int(d.Minutes()))
	case d < 24*time.Hour:
		return locales.HoursAgo(cx, int(d.Hours()))
	}
	return locales.DaysAgo(cx, int(d.Hours()/24))
}
