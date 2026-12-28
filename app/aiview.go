package main

import (
	"cmp"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/icons/lucide"
	"github.com/nsgo-dev/nsgo/ui"

	"github.com/aimpact-client/aimpact-kit/app/locales"
)

func (a *aiState) view(cx *core.Scope) core.Node {
	colors := ui.ColorsOf(cx)
	return core.View{Style: core.Style{Gap: 20}, Children: []core.Node{
		core.Text{Content: locales.AiTitle(cx), Role: core.RoleHeader, Style: ui.TypeHeading},
		core.Dynamic(func(cx *core.Scope) core.Node {
			switch {
			case a.engine.Get() == nil && a.fail.Get().problem == problemStart:
				return card(cx, a.failureNote(cx),
					row(ui.Button{TestID: "ai-restart", Variant: ui.ButtonSecondary, Text: locales.Retry(cx), OnPress: a.start}))
			case a.engine.Get() == nil:
				return row(ui.Spinner{Size: 16}, ui.Text(locales.AiStarting(cx), 13, ui.Regular, colors.Muted))
			case a.connected() && !a.editing.Get():
				return a.current(cx)
			}
			return a.setup(cx)
		}),
	}}
}

// current is the service in use, and Pi's version.
func (a *aiState) current(cx *core.Scope) core.Node {
	c := a.choice.GetUntracked()
	rows := []core.Node{ui.FormRow{Icon: lucide.Bot, Title: providerName(c.Provider), Detail: c.ModelName, TestID: "ai-current",
		Control: row(ui.Badge{Variant: ui.BadgeSuccess, Text: locales.AiConnected(cx)},
			ui.Button{TestID: "ai-change", Variant: ui.ButtonSecondary, Size: ui.SizeSmall, Text: locales.AiChange(cx), OnPress: a.edit})},
		a.piRow(cx)}
	return core.View{Style: core.Style{Gap: 12}, Children: []core.Node{
		ui.FormSection{Children: rows, Footer: locales.AiConsent(cx, providerName(c.Provider))},
		a.failureNote(cx),
	}}
}

func (a *aiState) piRow(cx *core.Scope) core.Node {
	colors := ui.ColorsOf(cx)
	return ui.FormRow{Icon: lucide.Download, Title: locales.AiPiVersion(cx), DetailFunc: func() string { return a.pi.Get().Version },
		Control: core.Dynamic(func(cx *core.Scope) core.Node {
			switch p := a.pi.Get(); {
			case p.Installing:
				return a.piProgress(cx)
			case p.Latest != "" && p.Latest != p.Version:
				return ui.Button{TestID: "pi-update", Size: ui.SizeSmall, Text: locales.AiPiUpdate(cx, p.Latest), OnPress: a.installPi}
			case p.Latest != "":
				return ui.Text(locales.AiPiLatest(cx), 13, ui.Regular, colors.Muted)
			}
			return nil
		})}
}

func (a *aiState) piProgress(cx *core.Scope) core.Node {
	colors := ui.ColorsOf(cx)
	text := func() string {
		if p := a.pi.Get().Percent; p >= 0 {
			return locales.AiPiDownloading(cx, p)
		}
		return locales.AiPiChecking(cx)
	}
	return core.View{TestID: "pi-progress", Style: core.Style{Gap: 6, Width: core.Pt(200)}, Children: []core.Node{
		ui.Progress{Value: func() float32 { return float32(max(a.pi.Get().Percent, 0)) },
			Indeterminate: func() bool { return a.pi.Get().Percent < 0 }, LabelFunc: text},
		ui.Tabular(ui.Textf(text, 12, ui.Regular, colors.Muted)),
	}}
}

// setup readies a service, and saves it once it answered.
func (a *aiState) setup(cx *core.Scope) core.Node {
	children := []core.Node{a.steps(cx), a.failureNote(cx)}
	if a.connected() {
		children = append(children, row(ui.Button{TestID: "ai-cancel", Variant: ui.ButtonGhost, Text: locales.Cancel(cx), OnPress: a.closeEdit}))
	}
	return core.View{Style: core.Style{Gap: 16}, Children: children}
}

// steps are Pi, the key and the model, in order.
func (a *aiState) steps(cx *core.Scope) core.Node {
	step := core.NewMemo(cx, func() int {
		switch {
		case a.pi.Get().Version == "":
			return 0
		case a.models.Get() == nil:
			return 1
		}
		return 2
	})
	return core.View{Style: core.Style{Gap: 16}, Children: []core.Node{
		ui.Stepper{Label: locales.AiTitle(cx), CompleteLabel: locales.AiStepDone(cx), Current: step.Get, Steps: []ui.StepperStep{
			{Label: locales.AiStepPi(cx)}, {Label: locales.AiStepKey(cx)}, {Label: locales.AiStepModel(cx)}}},
		core.Dynamic(func(cx *core.Scope) core.Node {
			switch step.Get() {
			case 0:
				return a.piStep(cx)
			case 1:
				return a.keyStep(cx)
			}
			return a.modelStep(cx)
		}),
	}}
}

func (a *aiState) piStep(cx *core.Scope) core.Node {
	return card(cx,
		core.Text{Content: locales.AiPiAbout(cx), Style: ui.TypeBody},
		core.Show{When: func() bool { return a.pi.Get().Installing },
			Then: a.piProgress,
			Else: func(cx *core.Scope) core.Node {
				return row(ui.Button{TestID: "pi-install", Icon: lucide.Download, Text: locales.AiPiInstall(cx), OnPress: a.installPi})
			}})
}

func (a *aiState) keyStep(cx *core.Scope) core.Node {
	working := func() bool { return a.busy.Get() != taskNone }
	stored := func() bool { return a.choice.Get().Provider == a.draft.Get().Provider }
	var options []ui.Option[string]
	for i, p := range providers {
		group := locales.AiServiceCommon(cx)
		if i >= len(commonProviders) {
			group = locales.AiServiceOther(cx)
		}
		options = append(options, ui.Option[string]{Value: p.id, Label: p.name, Group: group, TestID: "provider-" + p.id})
	}
	return core.View{Style: core.Style{Gap: 12}, Children: []core.Node{
		ui.FormSection{Footer: locales.AiKeyNote(cx), Children: []core.Node{
			ui.FormRow{Title: locales.AiService(cx), Control: ui.Select[string]{TestID: "provider", Label: locales.AiService(cx), Options: options, Disabled: working,
				Searchable: true, SearchPlaceholder: locales.AiServiceSearch(cx), Empty: locales.AiServiceNone(cx), Style: core.Style{Width: core.Pt(280)},
				Value:    func() string { return a.draft.Get().Provider },
				OnChange: a.pick}},
			ui.FormField{Title: locales.AiKey(cx), Input: base.Input{TestID: "key", Masked: true, Value: a.key.Get, OnChange: a.key.Set, Disabled: working,
				AutoCapitalize: core.AutoCapitalizeNone, NoAutoCorrect: true,
				PlaceholderFunc: func() string {
					if stored() {
						return locales.AiKeyStored(cx)
					}
					return locales.AiKeyPlaceholder(cx)
				}}},
		}},
		row(ui.Button{TestID: "ai-next", Text: locales.AiNext(cx), OnPress: a.prepare, Busy: working, BusyLabel: locales.AiChecking(cx),
			Disabled: func() bool { return a.key.Get() == "" && !stored() }}),
	}}
}

func (a *aiState) modelStep(cx *core.Scope) core.Node {
	working := func() bool { return a.busy.Get() != taskNone }
	var options []ui.Option[string]
	for _, m := range a.models.GetUntracked() {
		options = append(options, ui.Option[string]{Value: m.ID, Label: cmp.Or(m.Name, m.ID), TestID: "model-" + m.ID})
	}
	return core.View{Style: core.Style{Gap: 12}, Children: []core.Node{
		ui.FormSection{Footer: locales.AiConsent(cx, providerName(a.draft.GetUntracked().Provider)), Children: []core.Node{
			ui.FormRow{Title: locales.AiModel(cx), Control: ui.Select[string]{TestID: "model", Label: locales.AiModel(cx), Options: options, Placeholder: locales.AiModelPick(cx),
				Searchable: len(options) > 10, SearchPlaceholder: locales.AiModelSearch(cx), Empty: locales.AiModelNone(cx), Disabled: working,
				Style:    core.Style{Width: core.Pt(280)},
				Value:    func() string { return a.draft.Get().Model },
				OnChange: func(id string) { a.draft.Update(func(c aiChoice) aiChoice { c.Model = id; return c }) }}},
		}},
		row(ui.Button{TestID: "ai-back", Variant: ui.ButtonGhost, Text: locales.AiBack(cx), Disabled: working, OnPress: a.back},
			ui.Button{TestID: "ai-test", Text: locales.AiTest(cx), OnPress: a.test, Busy: working, BusyLabel: locales.AiTesting(cx),
				Disabled: func() bool { return a.draft.Get().Model == "" }}),
	}}
}

func (a *aiState) failureNote(cx *core.Scope) core.Node {
	colors := ui.ColorsOf(cx)
	return core.Dynamic(func(cx *core.Scope) core.Node {
		f := a.fail.Get()
		if f.problem == problemNone {
			return nil
		}
		detail := ui.Text(f.detail, 12, ui.Regular, colors.Muted)
		detail.MaxLines, detail.Selectable = 2, core.SelectableOn
		return core.View{TestID: "ai-failure", Style: core.Style{Gap: 4}, Children: []core.Node{
			note(cx, lucide.TriangleAlert, colors.Danger, f.problem.text(cx)), detail}}
	})
}
