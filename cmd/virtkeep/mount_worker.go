package main

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/inode64/virtkeep/internal/browse"
)

const (
	mountName   = "mount"
	mountWorker = "__mount"
)

type mountResult struct {
	Failure string         `json:"failure,omitempty"`
	Session browse.Session `json:"session"`
	Report  recoveryReport `json:"report"`
}

var errMount = errors.New("mount failed")

func mountCommand(ctx context.Context, arguments []string, stdout, stderr io.Writer) error {
	return openMount(ctx, mountName, arguments, stdout, stderr, nil)
}

// serveMount owns all layers. If the caller goes away before the handshake, Show unwinds them.
func serveMount(ctx context.Context, arguments []string, stdout, _ io.Writer) error {
	encoder := jsontext.NewEncoder(stdout)
	diagnostics := &recoveryOutput{Writer: io.Discard, report: recoveryReport{}}
	ready := func(session browse.Session) error {
		err := json.MarshalEncode(encoder, mountResult{Report: diagnostics.report, Session: session, Failure: ""})
		if err != nil {
			return fmt.Errorf("report the mount: %w", err)
		}

		return nil
	}

	err := openMount(ctx, mountName, arguments, io.Discard, diagnostics, ready)
	if err != nil {
		// It can have the output of restic cut in the middle of a character, and JSON does not accept that.
		failure := strings.ToValidUTF8(err.Error(), string(utf8.RuneError))

		return errors.Join(
			err,
			json.MarshalEncode(
				encoder,
				mountResult{Report: diagnostics.report, Session: browse.Session{}, Failure: failure},
			),
		)
	}

	return nil
}

// Start another instance of this binary so that the session outlives the terminal or MCP request.
// Its standard streams must not keep an SSH or MCP connection open.
func startMount(ctx context.Context, arguments []string, output, warnings io.Writer) error {
	//nolint:gosec // The executable is this process, and the arguments have passed the mount parser.
	command := exec.CommandContext(
		context.WithoutCancel(ctx),
		"/proc/self/exe",
		append([]string{mountWorker}, arguments...)...,
	)

	var attributes syscall.SysProcAttr

	attributes.Setsid = true
	command.SysProcAttr = &attributes

	pipe, err := command.StdoutPipe()
	if err != nil {
		return fmt.Errorf("create the readiness pipe: %w", err)
	}

	err = command.Start()
	if err != nil {
		return fmt.Errorf("start the mount: %w", err)
	}

	stop := context.AfterFunc(ctx, func() {
		signalErr := command.Process.Signal(syscall.SIGTERM)
		if signalErr != nil {
			return
		}
	})

	var result mountResult

	err = json.UnmarshalDecode(jsontext.NewDecoder(pipe), &result)
	if !stop() || err != nil || result.Failure != "" {
		return errors.Join(ctx.Err(), err, fmt.Errorf("%w: %s", errMount, result.Failure),
			command.Wait(), result.Report.send(warnings))
	}

	go func() {
		waitErr := command.Wait()
		if waitErr != nil {
			return
		}
	}()

	err = result.Report.send(warnings)
	if err != nil {
		return err
	}

	return write(output, "%s mounted on %s until %s\n", result.Session.Snapshot,
		result.Session.Directory, formatTime(result.Session.Until))
}
