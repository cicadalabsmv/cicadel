package kit

import "github.com/cicadalabsmv/cicadel/pkg/ui"

// Exports returns the ui.Export entries (contract version 1) for every component
// in ui/kit so applications can register and override them via App.Components.
func Exports() []ui.Export {
	return []ui.Export{
		AppShell.Export(1),
		AuthShell.Export(1),
		MarketingShell.Export(1),
		PageHeader.Export(1),
		Breadcrumbs.Export(1),
		Tabs.Export(1),
		Section.Export(1),
		Card.Export(1),
		StatGrid.Export(1),
		DataTable.Export(1),
		CardGrid.Export(1),
		DetailList.Export(1),
		SearchFilterBar.Export(1),
		EmptyState.Export(1),
		Pagination.Export(1),
		ModelForm.Export(1),
		FormCard.Export(1),
		SubmitBar.Export(1),
		ConfirmAction.Export(1),
		Button.Export(1),
		LinkButton.Export(1),
		Alert.Export(1),
		Badge.Export(1),
		FlashBanner.Export(1),
		Avatar.Export(1),
	}
}
