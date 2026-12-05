package delivery

import (
	"context"
	"os"
	"strings"

	"github.com/brettinternet/tell/internal/config"
)

type childConfigKey struct{}
type childAllowEnvKey struct{}

func childContext(ctx context.Context, cfg config.Config) context.Context {
	return context.WithValue(ctx, childConfigKey{}, cfg)
}

func withAllowedChildEnv(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, childAllowEnvKey{}, name)
}

func childEnv(ctx context.Context, env []string) []string {
	if env == nil {
		env = os.Environ()
	}
	cfg, ok := ctx.Value(childConfigKey{}).(config.Config)
	if !ok {
		return env
	}
	filtered := cfg.ProviderEnv(env)
	if allowed, _ := ctx.Value(childAllowEnvKey{}).(string); allowed != "" {
		for _, entry := range env {
			if key, val, found := strings.Cut(entry, "="); found && key == allowed {
				filtered = replaceEnvironment(filtered, allowed, val)
				break
			}
		}
	}
	return filtered
}
