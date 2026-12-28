package main

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/icons/lucide"
	"github.com/nsgo-dev/nsgo/ui"

	"github.com/aimpact-client/aimpact-kit/app/locales"
	"github.com/aimpact-client/aimpact-kit/mail"
)

func moodBadge(cx *core.Scope, m mail.Mood) core.Node {
	switch m {
	case mail.Urgent:
		return ui.Badge{Variant: ui.BadgeWarn, Text: locales.MoodUrgent(cx)}
	case mail.Upset:
		return ui.Badge{Variant: ui.BadgeDanger, Text: locales.MoodUpset(cx)}
	}
	return ui.Badge{Text: locales.MoodCalm(cx)}
}

func stateBadge(cx *core.Scope, s mail.State) core.Node {
	switch s {
	case mail.Queued:
		return ui.Badge{Variant: ui.BadgeAccent, Text: locales.StateQueued(cx)}
	case mail.Drafted:
		return ui.Badge{Variant: ui.BadgeSuccess, Text: locales.TodayDrafted(cx)}
	case mail.Answered:
		return ui.Badge{Variant: ui.BadgeSuccess, Text: locales.StateAnswered(cx)}
	}
	return ui.Badge{Text: locales.StateClosed(cx)}
}

// stateNote says what comes next for a thread that is not open.
func stateNote(cx *core.Scope, s mail.State) string {
	switch s {
	case mail.Queued:
		return locales.StateQueuedNote(cx)
	case mail.Drafted:
		return locales.MailSaved(cx)
	case mail.Answered:
		return locales.StateAnsweredNote(cx)
	}
	return locales.StateClosedNote(cx)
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

func (f filter) has(t mail.Thread, now time.Time) bool {
	switch f {
	case filterWaiting:
		return t.State == mail.Open
	case filterDrafted:
		return t.State == mail.Drafted
	case filterOverdue:
		return t.State == mail.Open && t.Age(now) > 24*time.Hour
	}
	return true
}

// mailbox is where the customer mail comes from.
type mailbox interface {
	// List returns the mail without its text, and whether it changed since the last call.
	List(ctx context.Context) (threads []mail.Thread, changed bool, err error)
	Thread(ctx context.Context, id string) (mail.Thread, error)
	// Save fails with a *mail.Conflict when version is not the draft's latest,
	// or when the thread is no longer open.
	Save(ctx context.Context, id string, reply int, text string, version int) (mail.Thread, error)
}

const (
	askEvery  = 5 * time.Second        // for news from other computers and phones
	saveAfter = 800 * time.Millisecond // from the last key
)

// desk is the customer mail and where the owner is in it. Its work runs off the
// graph's goroutine and comes back through Post.
type desk struct {
	app      *core.Scope
	box      mailbox // nil when there is no mail to show
	demo     bool
	threads  *core.Signal[[]mail.Thread]
	loaded   *core.Signal[bool]
	offline  *core.Signal[bool]
	filter   *core.Signal[filter]
	selected *ui.Selection
	// full holds the open thread and those with unsaved drafts, with their text.
	full *core.Signal[map[string]mail.Thread]
	// reading holds the threads being read, one read each at a time, and stale
	// those to read again: something changed since, or it failed.
	reading, stale map[string]bool
	// direction is by thread, so going back to one finds it as it was left.
	direction *core.Signal[map[string]int]
	edits     *core.Signal[map[draftKey]edit]
}

type draftKey struct {
	thread string
	reply  int
}

// edit is a draft that is not saved yet.
type edit struct {
	text    string
	version int // the one it was written over
	typed   int // counts changes, so that only the last one starts a save
	saving  bool
	failed  bool
	theirs  bool // somebody saved another draft first, and the owner has to choose
}

func newDesk(app *core.Scope, box mailbox, demo bool) *desk {
	d := &desk{app: app, box: box, demo: demo,
		threads:   core.NewSignalFunc[[]mail.Thread](app, nil, nil),
		loaded:    core.NewSignal(app, false),
		offline:   core.NewSignal(app, false),
		filter:    core.NewSignal(app, filterAll),
		selected:  ui.NewSelection(app, false),
		full:      core.NewSignalFunc(app, map[string]mail.Thread{}, nil),
		reading:   map[string]bool{},
		stale:     map[string]bool{},
		direction: core.NewSignalFunc(app, map[string]int{}, nil),
		edits:     core.NewSignalFunc(app, map[draftKey]edit{}, nil),
	}
	if box != nil {
		go d.follow(app.Context())
	}
	return d
}

func (d *desk) connected() bool { return d.box != nil }

// follow asks for news until the app ends.
func (d *desk) follow(ctx context.Context) {
	for {
		threads, changed, err := d.box.List(ctx)
		d.app.Post(func() {
			d.offline.Set(err != nil)
			if err != nil {
				return
			}
			if changed {
				d.threads.Set(threads)
				d.loaded.Set(true)
				// A thread that is gone from the list may no longer be read
				// here. The others are read when they are opened again.
				full := map[string]mail.Thread{}
				clear(d.stale)
				for _, t := range threads {
					known, ok := d.full.GetUntracked()[t.ID]
					if d.selected.Has(t.ID) || d.unsaved(t.ID) >= 0 {
						d.stale[t.ID] = true
						if ok {
							full[t.ID] = known
						}
					}
				}
				d.full.Set(full)
			}
			for id := range d.stale {
				d.fetch(id)
			}
			for key, e := range d.edits.GetUntracked() {
				if e.failed {
					d.save(key)
				}
			}
		})
		select {
		case <-ctx.Done():
			return
		case <-time.After(askEvery):
		}
	}
}

// fetch reads all of a thread. If that fails, follow tries again.
func (d *desk) fetch(id string) {
	if d.reading[id] {
		d.stale[id] = true
		return
	}
	d.reading[id] = true
	delete(d.stale, id)
	go func() {
		t, err := d.box.Thread(d.app.Context(), id)
		d.app.Post(func() {
			delete(d.reading, id)
			switch {
			case errors.Is(err, mail.ErrNotFound):
				delete(d.stale, id)
			case err != nil:
				d.stale[id] = true
			default:
				d.keep(t)
				if d.stale[id] {
					d.fetch(id)
				}
			}
		})
	}()
}

// keep takes a thread from the hub, unless a save has overtaken that answer.
func (d *desk) keep(t mail.Thread) {
	for i, known := range d.full.GetUntracked()[t.ID].Replies {
		if i < len(t.Replies) && t.Replies[i].Version < known.Version {
			return
		}
	}
	d.full.Set(with(d.full.GetUntracked(), t.ID, t))
}

// chosen is the reply being worked on, here or else on another device, or -1.
func (d *desk) chosen(t mail.Thread) int {
	if i, ok := d.direction.Get()[t.ID]; ok {
		return i
	}
	if t.Chosen != nil {
		return *t.Chosen
	}
	return -1
}

// text is the draft as the owner sees it.
func (d *desk) text(key draftKey) string {
	if e, ok := d.edits.Get()[key]; ok {
		return e.text
	}
	return d.reply(key).Draft
}

func (d *desk) reply(key draftKey) mail.Reply {
	if replies := d.full.Get()[key.thread].Replies; key.reply < len(replies) {
		return replies[key.reply]
	}
	return mail.Reply{}
}

// unsaved is a reply of the thread whose draft is not saved yet, or -1.
func (d *desk) unsaved(id string) int {
	for key := range d.edits.Get() {
		if key.thread == id {
			return key.reply
		}
	}
	return -1
}

func (d *desk) setEdit(key draftKey, e edit) { d.edits.Set(with(d.edits.GetUntracked(), key, e)) }

func (d *desk) dropEdit(key draftKey) {
	edits := maps.Clone(d.edits.GetUntracked())
	delete(edits, key)
	d.edits.Set(edits)
}

// write takes what the owner typed, and saves it once they pause.
func (d *desk) write(key draftKey, text string) {
	e, ok := d.edits.GetUntracked()[key]
	if !ok {
		e.version = d.reply(key).Version
	}
	e.text = text
	e.typed++
	d.setEdit(key, e)
	d.saveLater(key, e.typed)
}

func (d *desk) saveLater(key draftKey, typed int) {
	time.AfterFunc(saveAfter, func() {
		d.app.Post(func() {
			if d.edits.GetUntracked()[key].typed == typed {
				d.save(key)
			}
		})
	})
}

func (d *desk) save(key draftKey) {
	e, ok := d.edits.GetUntracked()[key]
	if !ok || e.saving || e.theirs {
		return
	}
	e.saving, e.failed = true, false
	d.setEdit(key, e)
	go func() {
		t, err := d.box.Save(d.app.Context(), key.thread, key.reply, e.text, e.version)
		d.app.Post(func() {
			now, ok := d.edits.GetUntracked()[key]
			if !ok {
				return // given up meanwhile
			}
			now.saving = false
			_, conflict := errors.AsType[*mail.Conflict](err)
			switch {
			case conflict:
				d.keep(t)
				now.theirs = true
			case errors.Is(err, mail.ErrNotFound):
				d.dropEdit(key) // it is no longer this person's to answer
				return
			case err != nil:
				now.failed = true
			default:
				d.keep(t)
				if now.typed == e.typed {
					d.dropEdit(key)
					return
				}
				now.version = t.Replies[key.reply].Version
				d.saveLater(key, now.typed)
			}
			d.setEdit(key, now)
		})
	}()
}

// settle ends a conflict with the owner's draft or with the other one.
func (d *desk) settle(key draftKey, mine bool) {
	if !mine {
		d.dropEdit(key)
		return
	}
	e := d.edits.GetUntracked()[key]
	e.theirs, e.version = false, d.reply(key).Version
	d.setEdit(key, e)
	d.save(key)
}

func (d *desk) count(f filter) int { return len(d.shown(f)) }

func (d *desk) shown(f filter) []mail.Thread {
	now := d.app.Now()
	var out []mail.Thread
	for _, t := range d.threads.Get() {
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
	if !d.connected() {
		return emptyState{icon: lucide.Mail, title: locales.MailDisconnected(cx), detail: locales.MailDisconnectedDetail(cx)}
	}
	var chips []core.Node
	for _, f := range filters {
		chips = append(chips, ui.ToggleButton{TestID: "filter-" + string(f),
			TextFunc: func() string { return f.name(cx) + " " + strconv.Itoa(d.count(f)) },
			On:       func() bool { return d.filter.Get() == f }, OnChange: func(bool) { d.filter.Set(f) }})
	}
	shown := core.NewMemoFunc(cx, func() []mail.Thread { return d.shown(d.filter.Get()) },
		func(a, b []mail.Thread) bool { return slices.EqualFunc(a, b, sameSummary) })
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
			return threadRow{item: func() mail.Thread {
				if i := r.Index(); i < len(shown.Get()) {
					return shown.Get()[i]
				}
				return mail.Thread{}
			}, now: d.app.Now}
		},
		Empty: core.Dynamic(func(cx *core.Scope) core.Node {
			switch {
			case d.loaded.Get():
				return emptyState{icon: lucide.Inbox, title: locales.MailEmpty(cx)}
			case d.offline.Get():
				return emptyState{icon: lucide.CloudOff, title: locales.MailOffline(cx)}
			}
			return emptyState{icon: lucide.Inbox, title: locales.MailLoading(cx)}
		}),
		Style: ui.FillRest}
	cx.Effect(func() {
		if id := current.Get(); id != "" {
			d.fetch(id)
		}
	})
	shape := core.NewMemoFunc(cx, func() mail.Thread { return d.full.Get()[current.Get()] }, sameShape)
	detail := core.Dynamic(func(cx *core.Scope) core.Node {
		if t := shape.Get(); t.ID != "" {
			return d.detail(cx, t, copied)
		}
		if current.Get() != "" {
			return emptyState{icon: lucide.MessagesSquare, title: locales.MailLoading(cx)}
		}
		return emptyState{icon: lucide.MessagesSquare, title: locales.MailPick(cx)}
	})
	return core.View{Style: ui.FillRest, Children: []core.Node{
		core.View{Style: core.Style{Padding: core.Symmetric(10, 16), Gap: 8}, Children: []core.Node{
			ui.ToggleGroup{Label: locales.MailList(cx), Children: chips, Style: core.Style{AlignSelf: core.AlignStart}},
			core.Show{When: func() bool { return d.offline.Get() && d.loaded.Get() }, Then: func(cx *core.Scope) core.Node {
				return core.View{TestID: "offline", Children: []core.Node{note(cx, lucide.CloudOff, ui.ColorsOf(cx).Warn, locales.MailOfflineShown(cx))}}
			}},
		}},
		ui.ResizablePanelGroup{Axis: base.Horizontal, HandleLabel: locales.ResizeList(cx), Style: ui.FillRest, Panels: []base.ResizablePanel{
			{Size: func() core.Points { return 300 }, MinSize: 240, MaxSize: 460, Children: []core.Node{list}},
			{MinSize: 340, Children: []core.Node{detail}},
		}},
	}}
}

// sameSummary is whether the list says the same about a and b.
func sameSummary(a, b mail.Thread) bool {
	return a.ID == b.ID && a.From == b.From && a.Subject == b.Subject && a.Intent == b.Intent && a.Need == b.Need &&
		a.Mood == b.Mood && a.Received == b.Received && a.State == b.State
}

// sameShape is whether the detail of a can stay for b. All the rest changes
// within it, so that neither a save nor another message takes the owner's
// cursor away.
func sameShape(a, b mail.Thread) bool {
	return a.ID == b.ID && a.State == b.State &&
		slices.EqualFunc(a.Replies, b.Replies, func(a, b mail.Reply) bool { return a.Direction == b.Direction })
}

// threadRow is a thread in the list: who, what they need, and how they feel.
type threadRow struct {
	item func() mail.Thread
	now  func() time.Time
}

func (r threadRow) Render(cx *core.Scope) core.Node {
	colors := ui.ColorsOf(cx)
	return core.View{Style: core.Style{Gap: 4, Padding: core.Symmetric(8, 4), FlexGrow: 1, MinWidth: core.Pt(0)}, Children: []core.Node{
		core.View{Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 8}, Children: []core.Node{
			ui.Cell{Child: core.Text{ContentFunc: func() string { return r.item().From }, MaxLines: 1, Style: ui.TypeLabel}},
			ui.Textf(func() string { return ago(cx, r.item().Age(r.now())) }, 12, ui.Regular, colors.Muted),
		}},
		core.Text{ContentFunc: func() string { return r.item().Need }, MaxLines: 1, Style: ui.TypeBody},
		core.Dynamic(func(cx *core.Scope) core.Node {
			t := r.item()
			badges := []core.Node{ui.Badge{Variant: ui.BadgeAccent, Text: t.Intent}, moodBadge(cx, t.Mood)}
			if t.State != mail.Open && t.ID != "" {
				badges = append(badges, stateBadge(cx, t.State))
			}
			return core.View{Style: core.Style{Direction: core.Row, Gap: 6}, Children: badges}
		}),
	}}
}

// detail is a thread to answer: the mail, the directions to choose from, and
// the reply to check.
func (d *desk) detail(cx *core.Scope, t mail.Thread, copied func()) core.Node {
	colors := ui.ColorsOf(cx)
	now := func() mail.Thread { return d.full.Get()[t.ID] }
	chosen := core.NewMemo(cx, func() int { return d.chosen(now()) }).Get
	summary := core.NewMemoFunc(cx, now, sameSummary)
	messages := core.NewMemoFunc(cx, func() []mail.Message { return now().Messages }, slices.Equal)
	children := []core.Node{
		core.View{Style: core.Style{Gap: 6}, Children: []core.Node{
			core.Text{TestID: "subject", ContentFunc: func() string { return summary.Get().Subject }, Role: core.RoleHeader, Style: ui.TypeHeading},
			core.Dynamic(func(cx *core.Scope) core.Node {
				t := summary.Get()
				return row(ui.Text(t.From, 13, ui.Medium, colors.Text), ui.Badge{Variant: ui.BadgeAccent, Text: t.Intent}, moodBadge(cx, t.Mood))
			}),
		}},
		core.Dynamic(func(cx *core.Scope) core.Node {
			var all []core.Node
			for _, m := range messages.Get() {
				all = append(all, message(cx, m, d.app.Now))
			}
			return core.View{TestID: "messages", Style: core.Style{Gap: 12}, Children: all}
		}),
	}
	switch {
	case t.State != mail.Open:
		children = append(children, note(cx, lucide.CircleCheck, colors.Up, stateNote(cx, t.State)),
			core.Dynamic(func(cx *core.Scope) core.Node {
				if i := d.unsaved(t.ID); i >= 0 {
					return d.leftover(cx, draftKey{t.ID, i}, copied)
				}
				return nil
			}))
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

func (d *desk) draft(cx *core.Scope, t mail.Thread, i int, copied func()) core.Node {
	colors := ui.ColorsOf(cx)
	key := draftKey{t.ID, i}
	text := func() string { return d.text(key) }
	return core.View{Style: core.Style{Gap: 8}, Children: []core.Node{
		ui.Text(locales.MailDraft(cx), 13, ui.Medium, colors.Text),
		ui.Input{TestID: "draft", Label: locales.MailDraft(cx), Multiline: true, Value: text,
			OnChange: func(v string) { d.write(key, v) },
			Style:    core.Style{MinHeight: core.Pt(150), FontSize: 14, LineHeight: 22}},
		core.Show{When: func() bool { return d.edits.Get()[key].theirs }, Then: func(cx *core.Scope) core.Node {
			return core.View{TestID: "conflict", Children: []core.Node{card(cx,
				note(cx, lucide.TriangleAlert, colors.Warn, locales.MailConflict(cx)),
				core.Text{TestID: "conflict-text", ContentFunc: func() string { return d.reply(key).Draft }, Selectable: core.SelectableOn, Style: core.Style{FontSize: 14, LineHeight: 22}},
				row(
					ui.Button{TestID: "conflict-theirs", Variant: ui.ButtonSecondary, Text: locales.MailConflictTheirs(cx), OnPress: func() { d.settle(key, false) }},
					ui.Button{TestID: "conflict-mine", Variant: ui.ButtonSecondary, Text: locales.MailConflictMine(cx), OnPress: func() { d.settle(key, true) }},
				))}}
		}},
		core.Show{When: func() bool { return d.edits.Get()[key].failed }, Then: func(cx *core.Scope) core.Node {
			return note(cx, lucide.CloudOff, colors.Warn, locales.MailUnsaved(cx))
		}},
		ui.Textf(func() string { return locales.MailReplyTo(cx, d.full.Get()[t.ID].ReplyTo) }, 12, ui.Regular, colors.Muted),
		row(
			// Nothing writes to Gmail yet.
			ui.Button{TestID: "save-draft", Text: locales.MailSave(cx), Disabled: func() bool { return true }},
			ui.Button{TestID: "copy-draft", Variant: ui.ButtonSecondary, Icon: lucide.Copy, Text: locales.MailCopy(cx), OnPress: func() {
				cx.SetClipboard(text())
				copied()
			}},
			ui.Text(d.saveNote(cx), 12, ui.Regular, colors.Muted),
		),
	}}
}

// message is one mail of a conversation. The shop's own stand a little aside.
func message(cx *core.Scope, m mail.Message, now func() time.Time) core.Node {
	colors := ui.ColorsOf(cx)
	style := core.Style{Gap: 4}
	if m.FromShop {
		style.Margin = core.Edges{Left: 32}
	}
	return core.View{Style: style, Children: []core.Node{
		ui.Textf(func() string { return m.From + "・" + ago(cx, m.Age(now())) }, 12, ui.Regular, colors.Muted),
		card(cx, core.Text{Content: m.Body, Selectable: core.SelectableOn, Style: core.Style{FontSize: 14, LineHeight: 22}}),
	}}
}

// leftover is what the owner typed when somebody confirmed an answer first.
// There is nothing left to save it to, but it is theirs to copy.
func (d *desk) leftover(cx *core.Scope, key draftKey, copied func()) core.Node {
	text := func() string { return d.text(key) }
	return core.View{TestID: "leftover", Children: []core.Node{card(cx,
		note(cx, lucide.TriangleAlert, ui.ColorsOf(cx).Warn, locales.MailLeftover(cx)),
		core.Text{ContentFunc: text, Selectable: core.SelectableOn, Style: core.Style{FontSize: 14, LineHeight: 22}},
		row(
			ui.Button{TestID: "copy-draft", Variant: ui.ButtonSecondary, Icon: lucide.Copy, Text: locales.MailCopy(cx), OnPress: func() {
				cx.SetClipboard(text())
				copied()
			}},
			ui.Button{TestID: "leftover-drop", Variant: ui.ButtonSecondary, Text: locales.MailLeftoverDrop(cx), OnPress: func() { d.dropEdit(key) }},
		))}}
}

func (d *desk) saveNote(cx *core.Scope) string {
	if d.demo {
		return locales.MailSaveDemo(cx)
	}
	return locales.MailSaveLater(cx)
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
