package repo

import "go.uber.org/fx"

func Module() fx.Option {
	return fx.Module("repo", fx.Provide(
		NewRelationsRepo,
		NewPrivacyRepo,
		NewPostsRepo,
		NewEntryPointRepo,
		NewNotifyRepo,
	))
}
