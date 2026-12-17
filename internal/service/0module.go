package service

import "go.uber.org/fx"

func Module() fx.Option {
	return fx.Module("service", fx.Provide(
		NewSwitchboardClient,
		NewHealth,
		NewRelationsService,
		NewPrivacyService,
		NewPostsService,
		NewSquareService,
		NewInteractionsService,
		NewNotifyService,
		NewMediaRevoker,
		NewPostViewService,
	), fx.Invoke(
		RegisterSwitchboard,
	))
}
