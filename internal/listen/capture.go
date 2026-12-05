package listen

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"
)

const defaultOutputTimeout = 5 * time.Second

type SourceOptions struct {
	Name          string
	Token         string
	Secret        string
	Addr          string
	RepositoryIDs []int64
	Timeout       time.Duration
}

type CaptureOptions struct {
	Sources []SourceOptions
	// From replaces sources with exported NDJSON envelopes; it requires OnEvent.
	From          io.Reader
	Out, Err      io.Writer
	OnEvent       func(Envelope, func(route, outcome, reason string), io.Writer)
	OnStop        func()
	outputTimeout time.Duration
}

type preparedSource struct {
	name    string
	run     func(context.Context, *admission, func(Envelope, string)) error
	cleanup func()
}

type sourceSpec struct {
	name    string
	prepare func() (preparedSource, error)
	mount   func(*httpRouter) error
}

type sourceError struct {
	reason  string
	message string
}

func (e *sourceError) Error() string        { return e.message }
func (e *sourceError) sourceReason() string { return e.reason }

func failureReason(err error) string {
	var reasonErr interface{ sourceReason() string }
	if errors.As(err, &reasonErr) {
		if reason := reasonErr.sourceReason(); isSafeReason(reason) {
			return reason
		}
	}
	return "source_failed"
}

func isSafeReason(reason string) bool {
	if reason == "" {
		return false
	}
	for i := 0; i < len(reason); i++ {
		c := reason[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

// Capture starts selected sources with one shared ingress buffer and dispatcher.
// Preparation (including loopback binds) completes before any provider connects.
func Capture(ctx context.Context, opts CaptureOptions) error {
	if opts.From != nil {
		if len(opts.Sources) > 0 || opts.OnEvent == nil {
			return errors.New("file input requires route evaluation and no listener sources")
		}
		malformed := false
		if err := runSources(ctx, opts, []sourceSpec{fileSpec(opts.From, &malformed)}); err != nil {
			return err
		}
		if malformed {
			return ErrMalformedInput
		}
		return nil
	}
	if len(opts.Sources) == 0 {
		return errors.New("no listener sources selected")
	}
	var specs []sourceSpec
	seen := map[string]bool{}
	for _, source := range opts.Sources {
		if seen[source.Name] {
			return errors.New("duplicate listener source")
		}
		seen[source.Name] = true
		switch source.Name {
		case "slack":
			specs = append(specs, slackSpec(source, production()))
		case "github":
			spec, err := githubSpec(source)
			if err != nil {
				return err
			}
			specs = append(specs, spec)
		case "pushover":
			spec, err := pushoverSpec(source)
			if err != nil {
				return err
			}
			specs = append(specs, spec)
		default:
			return errors.New("unknown listener source")
		}
	}
	return runSources(ctx, opts, specs)
}

func runSources(ctx context.Context, opts CaptureOptions, specs []sourceSpec) error {
	sourceCtx, cancelSources := context.WithCancel(ctx)
	defer cancelSources()
	outputTimeout := opts.outputTimeout
	if outputTimeout <= 0 {
		outputTimeout = defaultOutputTimeout
	}
	a := newAdmission()
	diagnostics := make(chan *outputRequest, 64)
	outputCtx, stopOutput := context.WithCancel(context.Background())
	defer stopOutput()
	failures := make(chan error, 1)
	fail := func(err error) {
		stopOutput()
		select {
		case failures <- err:
		default:
		}
	}
	queueDiagnostic := func(line string) {
		// File input outpaces any terminal, so it waits for receipt output
		// instead of failing; a stalled writer still cancels outputCtx.
		if opts.From != nil {
			select {
			case diagnostics <- &outputRequest{data: []byte(line)}:
			case <-outputCtx.Done():
			}
			return
		}
		select {
		case diagnostics <- &outputRequest{data: []byte(line)}:
		default:
			fail(errors.New("listener diagnostic output busy"))
		}
	}
	receipts := make(map[string]func(Envelope, string), len(specs))
	for _, spec := range specs {
		name := spec.name
		receipts[name] = func(e Envelope, outcome string) {
			line := fmt.Sprintf("tell listen: source=%s outcome=%s\n", name, outcome)
			if e.ID != "" {
				line = fmt.Sprintf("tell listen: source=%s id=%q type=%q outcome=%s\n", e.Source, e.ID, e.Type, outcome)
			}
			queueDiagnostic(line)
		}
	}
	actionReceipt := func(e Envelope, route, outcome, reason string) {
		line := fmt.Sprintf("tell listen: source=%s id=%q type=%q route=%q outcome=%s", e.Source, e.ID, e.Type, route, outcome)
		if reason != "" {
			line += " reason=" + reason
		}
		queueDiagnostic(line + "\n")
	}
	outputDone := make(chan struct{}, 2)
	eventsDone := make(chan struct{})
	if opts.OnEvent == nil {
		go func() {
			outputBytes(outputCtx, opts.Out, a.events, outputTimeout, fail)
			outputDone <- struct{}{}
		}()
	} else {
		deliveryWriter := &queuedWriter{queue: diagnostics, fail: fail, ctx: outputCtx}
		go func() {
			handleEvents(a.events, opts.OnEvent, actionReceipt, deliveryWriter)
			close(eventsDone)
			outputDone <- struct{}{}
		}()
	}
	go func() { output(outputCtx, opts.Err, diagnostics, outputTimeout, fail); outputDone <- struct{}{} }()

	router := newHTTPRouter()
	prepared := make([]preparedSource, 0, len(specs))
	var result error
	var failedSource string
	for _, spec := range specs {
		if ctx.Err() != nil {
			break
		}
		if spec.mount != nil {
			if err := spec.mount(router); err != nil {
				failedSource = spec.name
				receipts[spec.name](Envelope{}, "failed reason=bind_failed")
				result = err
				break
			}
		}
		if spec.prepare != nil {
			src, err := spec.prepare()
			if err != nil {
				failedSource = spec.name
				receipts[spec.name](Envelope{}, "failed reason=bind_failed")
				result = err
				break
			}
			if src.name == "" {
				src.name = spec.name
			}
			prepared = append(prepared, src)
		}
	}
	if result == nil && ctx.Err() == nil && router.hasRoutes() {
		prepared = append(prepared, router.preparedSource(receipts))
	}
	if result != nil || ctx.Err() != nil {
		router.close()
		for _, src := range prepared {
			if src.cleanup != nil {
				src.cleanup()
			}
		}
		prepared = nil
	}
	type sourceResult struct {
		name string
		err  error
	}
	sourceDone := make(chan sourceResult, len(prepared))
	for _, src := range prepared {
		receipt := receipts[src.name]
		go func(src preparedSource) {
			sourceDone <- sourceResult{name: src.name, err: src.run(sourceCtx, a, receipt)}
		}(src)
	}
	completed := 0
	if result == nil && len(prepared) > 0 {
		select {
		case <-ctx.Done():
		case result = <-failures:
		case source := <-sourceDone:
			completed++
			failedSource = source.name
			result = source.err
			if ctx.Err() != nil {
				result = nil
			}
		}
	}
	// Closing admission under its mutex makes shutdown races return 503 without
	// reserving an ID or digest, then cancellation closes every source.
	a.close()
	cancelSources()
	for ; completed < len(prepared); completed++ {
		source := <-sourceDone
		if result == nil && source.err != nil {
			result, failedSource = source.err, source.name
		}
	}
	if result != nil && failedSource != "" && len(prepared) > 0 {
		receipts[failedSource](Envelope{}, "failed reason="+failureReason(result))
	}
	close(a.events)
	if opts.OnEvent != nil {
		<-eventsDone
		if opts.OnStop != nil {
			opts.OnStop()
		}
	}
	close(diagnostics)
	<-outputDone
	<-outputDone
	select {
	case err := <-failures:
		if result == nil {
			result = err
		}
	default:
	}
	return result
}
