package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/brettinternet/tell/internal/config"
	"github.com/brettinternet/tell/internal/delivery"
	urfave "github.com/urfave/cli/v3"
)

func notify(ctx context.Context, cmd *urfave.Command) error {
	cfg, err := loadSettings(cmd)
	if err != nil {
		return delivery.NewResult("", "config", "invalid_config", err.Error())
	}
	route := cfg.Notify.Via
	if cmd.NArg() == 0 {
		return delivery.NewResult(route, "usage", "invalid_input", "notify requires a message or - for stdin")
	}
	kind := cmd.String("type")
	switch kind {
	case "info", "success", "warning", "failure":
	default:
		return delivery.NewResult(route, "usage", "invalid_type", fmt.Sprintf("invalid --type %q; must be info, success, warning, or failure%s", usageValue(cmd, kind), config.DidYouMean(kind, "info", "success", "warning", "failure")))
	}
	if message := selectLevel(cmd, &cfg); message != "" {
		return delivery.NewResult(route, "usage", "invalid_level", message)
	}
	route = cfg.Notify.Via
	if cmd.IsSet("url") && !delivery.ValidURL(cmd.String("url")) {
		return delivery.NewResult(route, "usage", "invalid_input", "--url must be an absolute http or https URL without credentials, whitespace, or control characters, at most 512 bytes")
	}
	if failure := checkPushoverOptions(cmd, cfg); failure != nil {
		return failure
	}
	body := strings.Join(cmd.Args().Slice(), " ")
	if cmd.NArg() == 1 && body == "-" {
		data, err := readMessage(ctx, cmd.Reader)
		if ctx.Err() != nil {
			return delivery.NewResult(route, "config", "cancelled", "notification cancelled before delivery")
		}
		if errors.Is(err, errInputTooLarge) {
			return delivery.NewResult(route, "config", "input_too_large", "notification stdin exceeds 1 MiB limit")
		}
		if err != nil {
			return delivery.NewResult(route, "config", "input_io", "could not read notification input")
		}
		body = string(data)
	}
	if strings.TrimSpace(body) == "" {
		return delivery.NewResult(route, "config", "empty_message", "notification message must not be empty")
	}
	title := cmd.String("title")
	if !cmd.IsSet("title") {
		title = filepath.Base(cfg.Project)
	}
	message := delivery.Message{
		Title:            title,
		TitleExplicit:    cmd.IsSet("title"),
		Body:             body,
		Type:             kind,
		URL:              cmd.String("url"),
		Level:            cmd.String("level"),
		PushoverTag:      cmd.String("pushover-tag"),
		PushoverCallback: cmd.String("pushover-callback"),
	}
	result := delivery.Notify(ctx, cfg, message, cmd.ErrWriter)
	if result.ExitCode() != 0 {
		return result
	}
	if cmd.Bool("json") {
		output := map[string]any{"outcome": result.Outcome, "route": result.Route, "redactions": result.Redactions, "attempts": result.Attempts}
		if result.Acknowledged {
			output["acknowledged"] = true
		}
		if result.Receipt != "" {
			output["receipt"] = result.Receipt
		}
		if err := emit(cmd, output); err != nil {
			return &resultWriteError{}
		}
	}
	return nil
}

const maxInputBytes = 1 << 20

var errInputTooLarge = errors.New("input exceeds maximum size")

// A blocked stdin must not prevent the process boundary from honoring signals.
// The reader belongs to the caller; do not close it. On cancellation the buffered
// channel lets the read finish independently if the caller later closes input.
func readMessage(ctx context.Context, reader io.Reader) ([]byte, error) {
	type inputResult struct {
		data []byte
		err  error
	}
	done := make(chan inputResult, 1)
	go func() {
		data, err := io.ReadAll(io.LimitReader(reader, maxInputBytes+1))
		if len(data) > maxInputBytes {
			done <- inputResult{nil, errInputTooLarge}
			return
		}
		done <- inputResult{data, err}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case result := <-done:
		return result.data, result.err
	}
}

type resultWriteError struct{}

func (*resultWriteError) Error() string {
	return "notification accepted but result output failed; do not resend blindly"
}

// Locate the command without mistaking a flag value or message for a command.
func notifyRequested(root *urfave.Command, args []string) bool {
	return commandRequested(root, args, "notify")
}

func commandRequested(root *urfave.Command, args []string, command string) bool {
	valueFlags := map[string]bool{}
	for _, flag := range root.Flags {
		if _, boolean := flag.(*urfave.BoolFlag); !boolean {
			for _, name := range flag.Names() {
				valueFlags[name] = true
			}
		}
	}
	for i := 1; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return i+1 < len(args) && args[i+1] == command
		}
		if !strings.HasPrefix(arg, "-") {
			return arg == command
		}
		name, _, hasValue := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		if valueFlags[name] && !hasValue {
			i++
		}
	}
	return false
}
