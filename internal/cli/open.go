package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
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
		ArgsUsage: "[URL]",
		Description: "Resolve and dispatch a URL using personal open.* configuration.\n" +
			"Supports tell://herdr focus links (workspace/tab/pane or herdr-core terminal), configured HTTPS Herdr focus links, Slack deep-link rewrites, and ordered browser/profile rules.\n\n" +
			"Examples:\n  tell open --dry-run https://github.com/acme/repo\n  tell open 'tell://herdr?workspace=w1A&tab=w1A:t1'\n  tell open 'tell://herdr?terminal=t7'\n  tell open --set-default",
		Flags: []urfave.Flag{
			&urfave.BoolFlag{Name: "dry-run", Usage: "Resolve the routing plan and print it without executing commands"},
			&urfave.BoolFlag{Name: "set-default", Usage: "Register Tell.app as the default macOS handler for http, https, and tell URLs"},
			&urfave.BoolFlag{Name: "check-default", Usage: "Check whether Tell.app is the default macOS handler for http, https, and tell URLs"},
		},
		Action: openURL,
	}
}

func openURL(ctx context.Context, cmd *urfave.Command) error {
	if cmd.Bool("set-default") || cmd.Bool("check-default") {
		if cmd.Bool("set-default") && cmd.Bool("check-default") {
			return delivery.NewResult("open", "usage", "invalid_input", "use only one of --set-default or --check-default")
		}
		if cmd.NArg() != 0 {
			return delivery.NewResult("open", "usage", "invalid_input", "--set-default and --check-default do not take a URL argument")
		}
		return manageDefaultBrowser(ctx, cmd, cmd.Bool("set-default"))
	}
	if cmd.NArg() != 1 {
		return delivery.NewResult("open", "usage", "invalid_input", "open requires exactly one URL")
	}
	cfg, err := loadSettings(cmd)
	if err != nil {
		return delivery.NewResult("open", "config", "invalid_config", err.Error())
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

func manageDefaultBrowser(ctx context.Context, cmd *urfave.Command, apply bool) error {
	if runtime.GOOS != "darwin" {
		return delivery.NewResult("open", "failed", "unsupported_platform", "--set-default and --check-default are only supported on macOS")
	}
	helper := delivery.DesktopHelper(runtime.GOOS)
	if helper == "" {
		return delivery.NewResult("open", "failed", "missing_helper", "Tell.app not found; install it with `task macos:install`")
	}
	mode := "default-status"
	if apply {
		mode = "set-default"
	}
	runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	proc := exec.CommandContext(runCtx, helper, mode)
	out, err := proc.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if text != "" {
		fmt.Fprintln(cmd.Root().Writer, text)
	}
	if err != nil {
		msg := "Tell.app is not the default handler for http, https, and tell URLs"
		if apply {
			msg = "could not set Tell.app as default handler; approve the macOS confirmation prompt or select Tell in System Settings -> Desktop & Dock -> Default web browser"
		}
		return delivery.NewResult("open", "failed", "default_browser_failed", msg)
	}
	return nil
}
