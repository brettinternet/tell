package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/brettinternet/tell/internal/delivery"
	"github.com/brettinternet/tell/internal/open"
	urfave "github.com/urfave/cli/v3"
)

func openCommand() *urfave.Command {
	return &urfave.Command{
		Name:      "open",
		Usage:     "Route a URL to Herdr, Slack, or a configured browser profile",
		ArgsUsage: "URL",
		Description: "Resolve and dispatch a URL using personal open.* configuration.\n" +
			"Supports tell://herdr focus links, configured HTTPS Herdr focus links, Slack deep-link rewrites, and ordered browser/profile rules.\n\n" +
			"Examples:\n  tell open --dry-run https://github.com/acme/repo\n  tell open 'tell://herdr?workspace=w1A&tab=w1A:t1'",
		Flags: []urfave.Flag{
			&urfave.BoolFlag{Name: "dry-run", Usage: "Resolve the routing plan and print it without executing commands"},
		},
		Action: openURL,
	}
}

func openURL(ctx context.Context, cmd *urfave.Command) error {
	cfg, err := loadSettings(cmd)
	if err != nil {
		return delivery.NewResult("open", "config", "invalid_config", err.Error())
	}
	if cmd.NArg() != 1 {
		return delivery.NewResult("open", "usage", "invalid_input", "open requires exactly one URL")
	}
	rawURL := cmd.Args().First()
	timeout, err := time.ParseDuration(cfg.Timeout)
	if err != nil || timeout <= 0 {
		timeout = 10 * time.Second
	}

	var plan open.Plan
	if cmd.Bool("dry-run") {
		plan, err = open.Resolve(cfg.Open, cfg.Herdr.Session, rawURL, runtime.GOOS, open.FindHerdr)
	} else {
		plan, err = open.Execute(ctx, timeout, cfg.Open, cfg.Herdr.Session, rawURL, runtime.GOOS)
	}
	if err != nil {
		return delivery.NewResult("open", "failed", "open_failed", err.Error())
	}

	if cmd.Root().Bool("json") {
		return json.NewEncoder(cmd.Root().Writer).Encode(struct {
			OK       bool           `json:"ok"`
			DryRun   bool           `json:"dry_run,omitempty"`
			Kind     string         `json:"kind"`
			Target   string         `json:"target"`
			Commands []open.Command `json:"commands"`
		}{
			OK:       true,
			DryRun:   cmd.Bool("dry-run"),
			Kind:     plan.Kind,
			Target:   plan.Target,
			Commands: plan.Commands,
		})
	}
	if cmd.Bool("dry-run") {
		fmt.Fprintf(cmd.Root().Writer, "%s -> %s\n", plan.Kind, plan.Target)
		for _, c := range plan.Commands {
			fmt.Fprintf(cmd.Root().Writer, "  %s\n", strings.Join(c.Argv, " "))
		}
	}
	return nil
}
