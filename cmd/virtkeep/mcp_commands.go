package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/inode64/virtkeep/internal/config"
)

const (
	toolVersion              = "get_version"
	toolCompletion           = "get_completion"
	toolPreviewBackup        = "preview_backup"
	toolPreviewConsolidation = "preview_consolidation"
	dryRunOption             = "-dry-run"
)

type machinesInput struct {
	Machines []string `json:"machines,omitempty" jsonschema:"machine names; omit for the default selection"`
}

// Zero is the internal marker for an omitted parallelism option.
type parallelism int

func (p *parallelism) UnmarshalJSON(data []byte) error {
	count, err := strconv.Atoi(string(data))
	if err != nil {
		return fmt.Errorf("parse parallelism: %w", err)
	}

	if count < 1 {
		return fmt.Errorf("%w: parallel and parallel_full must allow at least one backup", errUsage)
	}

	*p = parallelism(count)

	return nil
}

type backupInput struct {
	RegionSize     flagText `json:"region_size,omitempty"     jsonschema:"region size such as 4MiB; changes force FULL"`
	Staging        flagText `json:"staging,omitempty"         jsonschema:"auto, never or always"`
	StagingLimit   flagText `json:"staging_limit,omitempty"   jsonschema:"maximum size for automatic staging"`
	ScratchReserve flagText `json:"scratch_reserve,omitempty" jsonschema:"minimum free space to retain"`
	Freeze         flagText `json:"freeze,omitempty"          jsonschema:"never, try or require"`
	PoweredOff     flagText `json:"powered_off,omitempty"     jsonschema:"fail or start in pause (start)"`
	Timeout        flagText `json:"timeout,omitempty"         jsonschema:"time limit per machine such as 2h"`

	Machines []string `json:"machines,omitempty" jsonschema:"machine names; omit for all configured machines"`

	Parallel     parallelism `json:"parallel,omitempty"      jsonschema:"maximum simultaneous backups"`
	ParallelFull parallelism `json:"parallel_full,omitempty" jsonschema:"maximum simultaneous full backups"`
	Compare      bool        `json:"compare,omitempty"       jsonschema:"read entire disks to check the recorded changes"`
}

type retentionInput struct {
	repositoryInput
	machinesInput
}

func (input repositoryInput) options() []string {
	if input.Secondary != nil {
		return []string{"-secondary=" + *input.Secondary}
	}

	return nil
}

func (input *backupInput) options() []string {
	var options []string

	for _, option := range []struct {
		name  string
		value flagText
	}{
		{regionSizeOption, input.RegionSize},
		{stagingOption, input.Staging},
		{"staging-limit", input.StagingLimit},
		{"scratch-reserve", input.ScratchReserve},
		{"freeze", input.Freeze},
		{"powered-off", input.PoweredOff},
		{"timeout", input.Timeout},
	} {
		if option.value != "" {
			options = append(options, "-"+option.name+"="+string(option.value))
		}
	}

	if input.Compare {
		options = append(options, "-compare")
	}

	if input.Parallel != 0 {
		options = append(options, "-parallel="+strconv.Itoa(int(input.Parallel)))
	}

	if input.ParallelFull != 0 {
		options = append(options, "-parallel-full="+strconv.Itoa(int(input.ParallelFull)))
	}

	return options
}

// Only the operator can choose a configuration file, binary or hypervisor connection.
// Keep the original flags separate from positional arguments, including names starting with a dash.
func (s *settings) callCLI(ctx context.Context, name string, options []string, arguments ...string) (any, error) {
	line := []string{name}
	if s.file != "" {
		line = append(line, "-config="+s.file)
	}

	s.flags.Visit(func(option *flag.Flag) {
		switch option.Name {
		case resticProgram:
		case "connect", "socket", "tpm-directory":
			if name != backupName && name != doctorName && name != restoreCommandName {
				return
			}
		default:
			return
		}

		line = append(line, "-"+option.Name+"="+option.Value.String())
	})

	line = append(line, options...)
	line = append(line, "--")
	line = append(line, arguments...)

	var output strings.Builder

	diagnostics := &recoveryOutput{Writer: io.Discard, report: recoveryReport{}}

	err := dispatch(ctx, line, &output, diagnostics)
	if err != nil {
		if failed, found := errors.AsType[*machinesError](err); found {
			err = errors.Join(err, failed.reasons)
		}

		// A restore that could not define the machine leaves its files, which can still be used.
		err = errors.Join(err, diagnostics.report.send(&output))

		if output.Len() != 0 {
			return nil, fmt.Errorf("%w\n%s", err, output.String())
		}

		return nil, err
	}

	if report := diagnostics.report; report.Selected.Snapshot != "" {
		return map[string]any{
			"output": output.String(), "selected": report.Selected,
			"skipped": report.Skipped, "warnings": report.Warnings,
		}, nil
	}

	return map[string]string{"output": output.String()}, nil
}

func (s *settings) addPreviews(server *mcp.Server) {
	addQuery(server, toolVersion, "Get the virtkeep version.",
		func(_ context.Context, _ noInput) (any, error) {
			return map[string]string{"version": buildVersion()}, nil
		})

	addQuery(server, toolCompletion, "Get the bash completion script for the CLI.",
		func(_ context.Context, _ noInput) (any, error) {
			return map[string]string{"bash": bashCompletion}, nil
		})

	addQuery(server, doctorName, "Check the environment, repositories and machines without sending notifications.",
		func(ctx context.Context, _ noInput) (any, error) {
			return s.callCLI(ctx, doctorName, nil)
		})

	addQuery(
		server,
		toolPreviewBackup,
		"Predict full or incremental reads, regions and staging without starting a backup.",
		func(ctx context.Context, input backupInput) (any, error) {
			return s.callCLI(ctx, backupName, append(input.options(), dryRunOption), input.Machines...)
		},
	)

	addQuery(server, toolPreviewConsolidation, "List backups retention would delete, without deleting or pruning.",
		func(ctx context.Context, input retentionInput) (any, error) {
			return s.callCLI(ctx, config.Consolidate, append(input.options(), dryRunOption), input.Machines...)
		})
}
