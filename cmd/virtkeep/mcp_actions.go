package main

import (
	"context"
	"errors"
	"strconv"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/inode64/virtkeep/internal/config"
)

const (
	toolTestNotifications = "test_notifications"
	toolNotifyStatus      = "notify_status"
)

var errConfirm = errors.New("review preview_consolidation and set confirm to true to delete backups")

type consolidationInput struct {
	repositoryInput

	Prune    *bool    `json:"prune,omitempty"    jsonschema:"free unused space after deletion (default true)"`
	Machines []string `json:"machines,omitempty" jsonschema:"machine names or UUIDs"`
	Confirm  bool     `json:"confirm"            jsonschema:"approve deletion under current retention"`
}

type replicateInput struct {
	retentionInput

	Parallel parallelism `json:"parallel,omitempty" jsonschema:"maximum simultaneous secondary repositories"`
}

func (input *replicateInput) options() []string {
	options := input.repositoryInput.options()
	if input.Parallel != 0 {
		options = append(options, "-parallel="+strconv.Itoa(int(input.Parallel)))
	}

	return options
}

type verifyInput struct {
	repositoryInput

	Snapshot       flagText    `json:"snapshot,omitempty"        jsonschema:"check one snapshot by ID or unique prefix"`
	Read           flagText    `json:"read,omitempty"            jsonschema:"read a data subset such as 5% or 1/7"`
	Machines       []string    `json:"machines,omitempty"        jsonschema:"names or UUIDs of the machines to check"`
	Parallel       parallelism `json:"parallel,omitempty"        jsonschema:"maximum simultaneous secondary repositories"`
	All            bool        `json:"all,omitempty"             jsonschema:"check every complete backup of each VM"`
	AllSecondaries bool        `json:"all_secondaries,omitempty" jsonschema:"verify every configured secondary repository"`
	Restore        bool        `json:"restore,omitempty"         jsonschema:"test restore in the working directory"`
}

type statusInput struct {
	repositoryInput

	MaxAge flagText `json:"max_age,omitempty" jsonschema:"default maximum age of a backup such as 26h"`
}

func (input *verifyInput) options() []string {
	options := input.repositoryInput.options()

	if input.Snapshot != "" {
		options = append(options, "-snapshot="+string(input.Snapshot))
	}

	if input.Read != "" {
		options = append(options, "-read="+string(input.Read))
	}

	if input.All {
		options = append(options, "-all")
	}

	if input.AllSecondaries {
		options = append(options, "-all-secondaries")
	}

	if input.Parallel != 0 {
		options = append(options, "-parallel="+strconv.Itoa(int(input.Parallel)))
	}

	if input.Restore {
		options = append(options, "-restore")
	}

	return options
}

// Actions are registered only when the operator enables them at startup.
func (s *settings) addActions(server *mcp.Server) {
	addAction(
		server,
		backupName,
		"Back up the selected machines and report the results. Use preview_backup first.",
		false,
		func(ctx context.Context, input backupInput) (any, error) {
			return s.callCLI(ctx, backupName, input.options(), input.Machines...)
		},
	)

	addAction(
		server,
		config.Replicate,
		"Copy pending snapshots to all configured secondary repositories, or only to the named secondary.",
		false,
		func(ctx context.Context, input replicateInput) (any, error) {
			return s.callCLI(ctx, config.Replicate, input.options(), input.Machines...)
		},
	)

	addAction(server, config.Verify, "Clean stale locks and verify backups, optionally testing restores.", true,
		func(ctx context.Context, input verifyInput) (any, error) {
			return s.callCLI(ctx, config.Verify, input.options(), input.Machines...)
		})

	addAction(
		server,
		config.Consolidate,
		"Delete snapshots under the current policy. Review preview_consolidation first.",
		true,
		func(ctx context.Context, input consolidationInput) (any, error) {
			if !input.Confirm {
				return nil, errConfirm
			}

			options := input.options()
			if input.Prune != nil {
				options = append(options, "-prune="+strconv.FormatBool(*input.Prune))
			}

			return s.callCLI(ctx, config.Consolidate, options, input.Machines...)
		},
	)

	s.addMaintenanceActions(server)
}

func (s *settings) addMaintenanceActions(server *mcp.Server) {
	addAction(
		server,
		config.Prune,
		"Free unused space in the primary repository or a named secondary repository.",
		true,
		func(ctx context.Context, input repositoryInput) (any, error) {
			return s.callCLI(ctx, config.Prune, input.options())
		},
	)

	addAction(server, toolNotifyStatus, "Check backup age and notify configured channels about late backups.", false,
		func(ctx context.Context, input statusInput) (any, error) {
			options := append(input.options(), "-notify")
			if input.MaxAge != "" {
				options = append(options, "-max-age="+string(input.MaxAge))
			}

			return s.callCLI(ctx, statusName, options)
		})

	addAction(server, toolTestNotifications, "Run doctor and send test messages to the configured channels.", false,
		func(ctx context.Context, _ noInput) (any, error) {
			return s.callCLI(ctx, doctorName, []string{"-notify"})
		})
}
