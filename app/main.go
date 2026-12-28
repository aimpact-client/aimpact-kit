// Command app is the shop owner's desktop window: what needs doing today, the
// customer mail with its suggested replies, and the settings.
package main

import (
	"net/http"
	"os"
	"slices"

	"github.com/nsgo-dev/nsgo"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/icons/lucide"
	"github.com/nsgo-dev/nsgo/ui"

	"github.com/aimpact-client/aimpact-kit/app/locales"
	"github.com/aimpact-client/aimpact-kit/mail"
)

func main() {
	// --demo shows made-up mail, marked as such, to try the screens without an
	// account.
	demo := slices.Contains(os.Args[1:], "--demo")
	nsgo.Run(func(app *core.Scope) {
		start(app, openEngine(app.DataDir()), openMail(app, demo), demo)
	},
		nsgo.WindowSize(1080, 720),
		nsgo.WindowConstraints(core.WindowConstraints{MinWidth: 860, MinHeight: 560}),
		nsgo.WindowMaterial(core.WindowMaterialSidebar))
}

// openMail returns the mail to show, or nil while there is none. Signing in to
// a company's hub is still to come, so KIT_HUB reaches only one that runs on
// this computer for development and takes KIT_HUB_AS at its word.
func openMail(app *core.Scope, demo bool) mailbox {
	if demo {
		return newDemoMail(app.Now())
	}
	if base := os.Getenv("KIT_HUB"); base != "" {
		return devHub(base, os.Getenv("KIT_HUB_AS"))
	}
	return nil
}

func devHub(base, as string) *mail.Hub {
	return &mail.Hub{Base: base, HTTP: &http.Client{Transport: asMember(as)}}
}

// asMember names the member to a development hub.
type asMember string

func (m asMember) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	request.Header.Set("X-As", string(m))
	return http.DefaultTransport.RoundTrip(request)
}

const (
	pageToday    = "today"
	pageService  = "service"
	pageSettings = "settings"

	sidebarKey = "mod+b"
)

// state is what outlives a page: leaving the settings must not stop a download.
type state struct {
	app     *core.Scope
	page    *core.Signal[string]
	sidebar *core.Persisted[bool]
	width   *core.Persisted[core.Points]
	toaster *ui.Toaster
	ai      *aiState
	desk    *desk
}

// start keeps the app's state and shows the main window.
func start(app *core.Scope, open func() (*engine, error), box mailbox, demo bool) {
	s := &state{
		app:     app,
		page:    core.NewSignal(app, pageToday),
		sidebar: core.NewPersisted(app, "sidebar.open", true, core.PersistOptions{}),
		width:   core.NewPersisted(app, "sidebar.width", core.Points(0), core.PersistOptions{}),
		toaster: ui.NewToaster(app),
		desk:    newDesk(app, box, demo),
	}
	s.ai = newAIState(app, open, func() {
		s.toaster.Show(ui.ToastContent{Type: ui.ToastSuccess, Title: locales.AiSaved(app)})
	})
	app.Effect(func() { desktop.SetApplicationMenu(app, s.menu()) })
	nsgo.SetMainView(app, s.root)
}

// The sidebar's look is a convenience, so a failed save only loses it at the
// next launch.
func (s *state) toggleSidebar() { _ = s.sidebar.Set(!s.sidebar.GetUntracked()) }

func (s *state) menu() []desktop.MenuItem {
	return []desktop.MenuItem{
		{Label: locales.AppName(s.app), Items: []desktop.MenuItem{
			{Role: desktop.MenuAbout}, {Separator: true},
			{Role: desktop.MenuHide}, {Role: desktop.MenuHideOthers}, {Role: desktop.MenuShowAll}, {Separator: true},
			{Role: desktop.MenuQuit},
		}},
		{Label: locales.MenuEdit(s.app), Items: []desktop.MenuItem{
			{Role: desktop.MenuUndo}, {Role: desktop.MenuRedo}, {Separator: true},
			{Role: desktop.MenuCut}, {Role: desktop.MenuCopy}, {Role: desktop.MenuPaste}, {Role: desktop.MenuSelectAll},
		}},
		{Label: locales.MenuView(s.app), Items: []desktop.MenuItem{
			{Label: locales.ShowSidebar(s.app), Shortcut: sidebarKey, Checkable: true, Checked: s.sidebar.Get(), OnSelect: s.toggleSidebar},
		}},
		{Label: locales.MenuWindow(s.app), Items: []desktop.MenuItem{
			{Role: desktop.MenuMinimize}, {Role: desktop.MenuZoom}, {Role: desktop.MenuToggleFullScreen},
		}},
	}
}

func (s *state) root(cx *core.Scope) core.Node {
	colors := ui.ColorsOf(cx)
	items := []ui.SidebarItem{
		{ID: pageToday, TextFunc: func() string { return locales.NavToday(cx) }, Icon: lucide.House, TestID: "nav-today"},
		{ID: pageService, TextFunc: func() string { return locales.NavService(cx) }, Icon: lucide.MessagesSquare, TestID: "nav-service"},
		{ID: pageSettings, TextFunc: func() string { return locales.NavSettings(cx) }, Icon: lucide.Settings, TestID: "nav-settings"},
	}
	title := func() string {
		switch s.page.Get() {
		case pageService:
			return locales.NavService(cx)
		case pageSettings:
			return locales.NavSettings(cx)
		}
		return locales.NavToday(cx)
	}
	var content []core.Node
	if s.desk.demo {
		content = append(content, core.View{TestID: "demo-notice",
			Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 8, Padding: core.Symmetric(8, 24)},
			StyleFunc: func() core.Style {
				return core.Style{Background: ui.Alpha(colors.Warn(), 0.14)}
			},
			Children: []core.Node{
				ui.Icon(lucide.FlaskConical, 14, colors.Warn),
				ui.Textf(func() string { return locales.DemoNotice(cx) }, 12, ui.Regular, colors.Text),
			}})
	}
	content = append(content, core.Dynamic(func(cx *core.Scope) core.Node {
		switch s.page.Get() {
		case pageService:
			return s.desk.view(cx, func() { s.toaster.Show(ui.ToastContent{Type: ui.ToastSuccess, Title: locales.MailCopied(cx)}) })
		case pageSettings:
			return s.ai.view(cx)
		}
		return s.today(cx)
	}))
	return core.View{Style: ui.FillRest, Children: []core.Node{
		ui.SidebarShell{TestID: "shell", Variant: ui.SidebarShellInset,
			Open: s.sidebar.Get, OnOpenChange: func(open bool) { _ = s.sidebar.Set(open) }, ToggleLabel: locales.ToggleSidebar(cx),
			Width: s.width.Get, OnWidthChange: func(w core.Points) { _ = s.width.Set(w) },
			DefaultWidth: 200, MaxWidth: 320, ResizeLabel: locales.ResizeSidebar(cx),
			Sidebar: []core.Node{ui.Sidebar{TestID: "sidebar", Selected: s.page.Get, OnSelect: s.page.Set,
				Sections: []ui.SidebarSection{{Items: items}}}},
			Header: []core.Node{core.Text{TestID: "title", ContentFunc: title, Role: core.RoleHeader,
				Style: core.Style{FontWeight: core.FontWeightSemibold}}},
			Content: content},
		ui.Toasts{Toaster: s.toaster, Placement: ui.ToastBottomEnd, CloseLabel: locales.Close(cx)},
	}}
}

// page is a scrolling column of a readable width.
func page(children ...core.Node) core.Node {
	return core.Scroll{Style: ui.FillRest, Children: []core.Node{
		core.View{Style: core.Style{Padding: core.All(24), Gap: 20, MaxWidth: core.Pt(720), Width: core.Pct(100)}, Children: children},
	}}
}

// row lines its children up, wrapping where the window is narrow.
func row(children ...core.Node) core.Node {
	return core.View{Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Wrap: core.Wrap, Gap: 8}, Children: children}
}
