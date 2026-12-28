package main

import (
	"strconv"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/icons/lucide"
	"github.com/nsgo-dev/nsgo/ui"

	"github.com/aimpact-client/aimpact-kit/app/locales"
)

// today shows what waits for the owner: the mail by what it needs, each count
// opening those threads, then what is left to set up.
func (s *state) today(cx *core.Scope) core.Node {
	var children []core.Node
	if s.desk.connected() {
		card := func(f filter, icon func() *core.SVG, tint func(ui.Colors) core.Color) core.Node {
			return statCard{filter: f, icon: icon, tint: tint, desk: s.desk, open: func() {
				s.desk.filter.Set(f)
				s.page.Set(pageService)
			}}
		}
		children = append(children, core.View{Style: core.Style{Direction: core.Row, Gap: 12}, Children: []core.Node{
			card(filterWaiting, lucide.Inbox, ui.Colors.Accent),
			card(filterDrafted, lucide.FileText, ui.Colors.Up),
			card(filterOverdue, lucide.Clock, ui.Colors.Warn),
		}})
	}
	children = append(children, core.Show{
		When: func() bool { return !s.ai.connected() || !s.company.connected() && !s.desk.demo },
		Then: func(cx *core.Scope) core.Node {
			return ui.FormSection{TestID: "setup", TitleFunc: func() string { return locales.TodaySetup(cx) }, Children: []core.Node{
				ui.FormRow{Icon: lucide.Bot, Title: locales.SetupAI(cx), Detail: locales.SetupAIDetail(cx),
					Control: core.Show{When: s.ai.connected,
						Then: func(cx *core.Scope) core.Node {
							return ui.Badge{Variant: ui.BadgeSuccess, Text: locales.Done(cx)}
						},
						Else: func(cx *core.Scope) core.Node {
							return ui.Button{TestID: "setup-ai", Size: ui.SizeSmall, Text: locales.SetupAIAction(cx),
								OnPress: func() { s.page.Set(pageSettings) }}
						}}},
				ui.FormRow{Icon: lucide.Mail, Title: locales.SetupGmail(cx), Detail: locales.SetupGmailDetail(cx),
					Control: core.Show{When: s.company.connected,
						Then: func(cx *core.Scope) core.Node {
							return ui.Badge{Variant: ui.BadgeSuccess, Text: locales.Done(cx)}
						},
						Else: func(cx *core.Scope) core.Node {
							return ui.Button{TestID: "setup-gmail", Size: ui.SizeSmall, Text: locales.SetupAIAction(cx),
								OnPress: func() { s.page.Set(pageSettings) }}
						}}},
			}}
		}})
	return page(children...)
}

// statCard is a count of the threads a filter shows, and the way to them.
type statCard struct {
	filter filter
	icon   func() *core.SVG
	tint   func(ui.Colors) core.Color
	desk   *desk
	open   func()
}

func (c statCard) Render(cx *core.Scope) core.Node {
	colors := ui.ColorsOf(cx)
	count := func() string { return strconv.Itoa(c.desk.count(c.filter)) }
	name := func() string { return c.filter.name(cx) }
	return core.View{TestID: "stat-" + string(c.filter), Role: core.RoleButton,
		LabelFunc: func() string { return name() + " " + count() },
		OnPress:   func(core.PressEvent) { c.open() },
		Style: core.Style{FlexGrow: 1, FlexBasis: core.Pt(0), MinWidth: core.Pt(0), Gap: 8, Padding: core.All(16),
			CornerRadius: 10, BorderWidth: 1},
		StyleFunc: func() core.Style {
			return core.Style{Background: colors.Raised(), BorderColor: colors.Border(),
				Active: &core.Style{Background: colors.Pressed()}}
		},
		Children: []core.Node{
			core.View{Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 6}, Children: []core.Node{
				ui.Icon(c.icon, 14, func() core.Color { return c.tint(colors) }),
				ui.Textf(name, 13, ui.Regular, colors.Muted),
			}},
			ui.Tabular(ui.Textf(count, 30, ui.Semibold, colors.Text)),
		}}
}
