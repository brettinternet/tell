package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/brettinternet/tell/internal/config"
	"github.com/brettinternet/tell/internal/delivery"
	urfave "github.com/urfave/cli/v3"
)

func send(ctx context.Context, cmd *urfave.Command) error {
	// Return even accepted results to Run so every send has exactly one receipt.
	cfg, err := loadSettings(cmd)
	if err != nil {
		return delivery.NewResult("", "config", "invalid_config", err.Error())
	}
	intent := cmd.String("intent")
	var result *delivery.Result
	switch {
	case cmd.NArg() == 0:
		result = delivery.NewResult(cfg.Send.Via, "usage", "invalid_input", "send requires a message or - for stdin")
	case intent != "inform" && intent != "request":
		result = delivery.NewResult(cfg.Send.Via, "usage", "invalid_intent", fmt.Sprintf("invalid --intent %q; must be inform or request%s", usageValue(cmd, intent), config.DidYouMean(intent, "inform", "request")))
	default:
		body := strings.Join(cmd.Args().Slice(), " ")
		if cmd.NArg() == 1 && body == "-" {
			data, err := readMessage(ctx, cmd.Reader)
			switch {
			case ctx.Err() != nil:
				result = delivery.NewResult(cfg.Send.Via, "config", "cancelled", "could not read send input")
			case errors.Is(err, errInputTooLarge):
				result = delivery.NewResult(cfg.Send.Via, "config", "input_too_large", "send stdin exceeds 1 MiB limit")
			case err != nil:
				result = delivery.NewResult(cfg.Send.Via, "config", "input_io", "could not read send input")
			default:
				body = string(data)
			}
		}
		if result == nil {
			result = delivery.Send(ctx, cfg, body, intent)
		}
	}
	if delivery.ValidRecipient(cfg.Send.Via, cfg.Send.To) {
		result.Recipient = cfg.Send.To
	}
	if intent == "inform" || intent == "request" {
		result.Intent = intent
	}
	return result
}

func renderSend(result *delivery.Result, jsonOutput bool, out, errOut io.Writer, style outputStyle) {
	reason := ""
	if result.Failure != nil {
		reason = " reason=" + result.Failure.Reason

	}
	fmt.Fprintf(errOut, "%s route=%q recipient=%q intent=%q outcome=%s%s\n", style.bold("tell send:"), result.Route, result.Recipient, result.Intent, style.outcome(result.Outcome), reason)
	if !jsonOutput && result.Failure != nil {
		prefix := style.failure("tell send:")
		if result.Outcome == "uncertain" {
			prefix = style.warning("tell send:")
		}
		fmt.Fprintf(errOut, "%s %s\n", prefix, humanReason("send/"+result.Route, result.Failure.Reason, result.Failure.Message))
	}
	if jsonOutput {
		// A failed output stream cannot change the dispatch outcome or invite retry.
		_ = json.NewEncoder(out).Encode(result)
	}
}
