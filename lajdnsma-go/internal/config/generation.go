package config

import "context"

type generationSettingsKey struct{}

// GenerationSettings pins the configuration used to build a request and its cache key.
type GenerationSettings struct {
	Settings   *Settings
	SafetyMode string
}

func WithGenerationSettings(ctx context.Context) context.Context {
	return context.WithValue(ctx, generationSettingsKey{}, CurrentGenerationSettings(ctx))
}

func CurrentGenerationSettings(ctx context.Context) GenerationSettings {
	if settings, ok := ctx.Value(generationSettingsKey{}).(GenerationSettings); ok {
		return settings
	}
	return GenerationSettings{Settings: Get(), SafetyMode: SafetyMode()}
}
