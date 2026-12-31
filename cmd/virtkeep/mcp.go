package main

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/inode64/virtkeep/internal/browse"
)

const (
	toolMachines     = "list_machines"
	toolMounts       = "list_mounts"
	toolRepositories = "list_repositories"
	toolInspect      = "inspect_snapshot"
	toolSnapshots    = "list_snapshots"
	toolStatus       = "get_status"

	// A year of backups of a few machines does not fit in the context of an assistant.
	defaultPoints = 50
)

// mcpCommand binds permissions to the server process, never to client requests.
func mcpCommand(ctx context.Context, arguments []string, _, stderr io.Writer) error {
	values := newSettings(mcpName, stderr)
	values.addLibvirt()
	allowWrite := values.flags.Bool("allow-write", false, "allow backups, maintenance, recovery and notifications")

	var root string

	values.flags.Func(
		"recovery-root",
		"trusted `directory` for MCP mounts and restores (default backup.directory/recovery)",
		nonEmpty(&root),
	)

	err := values.parseExactly(0, arguments)
	if err != nil {
		return err
	}

	if root == "" {
		root = filepath.Join(values.Backup.Directory, "recovery")
	}

	if !filepath.IsAbs(root) {
		return fmt.Errorf("%w: -recovery-root must be absolute", errUsage)
	}

	server := values.mcpServer()
	if *allowWrite {
		values.addActions(server)
		values.addRecovery(server, filepath.Clean(root))
	}

	err = server.Run(ctx, &mcp.StdioTransport{})
	if err != nil && ctx.Err() == nil {
		return fmt.Errorf("serve MCP: %w", err)
	}

	return nil
}

type noInput struct{}

// flagText keeps omission distinct from an explicit empty string in MCP requests.
// Otherwise an empty selector can silently widen the operation to the default selection.
type flagText string

func (o *flagText) UnmarshalText(text []byte) error {
	return nonEmpty(o)(string(text))
}

type repositoryInput struct {
	Secondary *string `json:"secondary,omitempty" jsonschema:"name from list_repositories; omit for the primary"`
}

// Each concurrent call must keep its own choice of repository.
func (s *settings) querySettings(input repositoryInput) (*settings, error) {
	query, configuration := *s, *s.Config
	query.Config = &configuration

	if input.Secondary != nil {
		err := query.useSecondary(*input.Secondary)
		if err != nil {
			return nil, err
		}
	}

	return &query, nil
}

type inspectInput struct {
	repositoryInput

	Snapshot        string `json:"snapshot"                   jsonschema:"ID or unique prefix (minimum 8 characters)"`
	AllowIncomplete bool   `json:"allow_incomplete,omitempty" jsonschema:"diagnose even incomplete snapshots"`
}

type snapshotsInput struct {
	repositoryInput

	From       flagText `json:"from,omitempty"        jsonschema:"inclusive start, date or time, yesterday, 12h, 2d or 1w"`
	To         flagText `json:"to,omitempty"          jsonschema:"inclusive end, date or time, yesterday, 12h, 2d or 1w"`
	Machines   []string `json:"machines,omitempty"    jsonschema:"names of the machines; all of them when it is empty"`
	Limit      int      `json:"limit,omitempty"       jsonschema:"how many of the newest backups to return (default 50)"`
	OnlyValid  bool     `json:"only_valid,omitempty"  jsonschema:"only identified, complete snapshots"`
	OnlyErrors bool     `json:"only_errors,omitempty" jsonschema:"only failed or unknown snapshots"`
	Latest     bool     `json:"latest,omitempty"      jsonschema:"last snapshot per VM in range, even if incomplete"`
}

func (s *settings) mcpServer() *mcp.Server {
	var program mcp.Implementation

	program.Name, program.Version = "virtkeep", buildVersion()
	server := mcp.NewServer(&program, nil)

	addQuery(server, toolMachines, "List the virtual machines of this host, their disks, and whether each disk can be "+
		"backed up. \"configured\" means that the scheduled backups include the machine, and \"whole\" that every "+
		"backup reads the disk whole.",
		func(ctx context.Context, _ noInput) (any, error) {
			machines, err := s.machines(ctx)

			return map[string]any{"machines": machines}, err
		})

	addQuery(server, toolMounts, "List this user's active virtkeep mounts, their snapshots and expiration times.",
		func(ctx context.Context, _ noInput) (any, error) {
			sessions, err := browse.Sessions(ctx)
			answer := map[string]any{"mounts": sessions}

			if errors.Is(err, browse.ErrNoAnswer) {
				answer["warning"] = err.Error()

				return answer, nil
			}

			return answer, err
		})

	s.addRepositoryQueries(server)
	s.addPreviews(server)

	return server
}

func (s *settings) addRepositoryQueries(server *mcp.Server) {
	addQuery(server, toolRepositories, "List the configured repositories and whether pending copies prevent deletion.",
		func(_ context.Context, _ noInput) (any, error) {
			return map[string]any{"repositories": s.repositories()}, nil
		})

	addQuery(server, toolSnapshots, "List the backups in the repository, the oldest first. Each one is independent of "+
		"the others; \"full\" only tells how it was read. Result is ok for the expected file count, failed "+
		"for missing files or unknown. Only complete points are eligible for recovery.",
		func(ctx context.Context, input snapshotsInput) (any, error) {
			query, err := s.querySettings(input.repositoryInput)
			if err != nil {
				return nil, err
			}

			points, err := query.snapshots(ctx, input)
			total := len(points)

			limit := defaultPoints
			if input.Limit > 0 {
				limit = input.Limit
			}

			return map[string]any{"total": total, "snapshots": points[max(0, total-limit):]}, err
		})

	addQuery(server, toolInspect, "Read consistency, disks and omissions. Optionally diagnose damaged regions.",
		func(ctx context.Context, input inspectInput) (any, error) {
			query, err := s.querySettings(input.repositoryInput)
			if err != nil {
				return nil, err
			}

			return query.inspect(ctx, input.Snapshot, input.AllowIncomplete)
		})

	addQuery(server, toolStatus, "Tell for each machine when its last complete backup was made. The state is \"ok\", "+
		"\"late\" when it is older than the configured limit or its date is in the future, or \"never\". "+
		"latest_result refers to the newest snapshot even if incomplete.",
		s.queryStatus)
}

func (s *settings) queryStatus(ctx context.Context, input statusInput) (any, error) {
	query, err := s.querySettings(input.repositoryInput)
	if err != nil {
		return nil, err
	}

	if input.MaxAge != "" {
		query.Backup.MaxAge, err = time.ParseDuration(string(input.MaxAge))
		if err != nil {
			return nil, fmt.Errorf("parse max_age: %w", err)
		}

		err = query.Backup.Validate()
		if err != nil {
			return nil, err
		}
	}

	statuses, err := query.status(ctx, nil)

	return map[string]any{"machines": statuses}, err
}

// addQuery adds a tool that only reads. Its errors reach the assistant, as the ones of the commands reach the terminal.
func addQuery[Input any](
	server *mcp.Server, name, description string, query func(context.Context, Input) (any, error),
) {
	var hints mcp.ToolAnnotations

	hints.ReadOnlyHint, hints.OpenWorldHint = true, new(false)
	addTool(server, name, description, hints, query)
}

func addAction[Input any](
	server *mcp.Server, name, description string, destructive bool, action func(context.Context, Input) (any, error),
) {
	var hints mcp.ToolAnnotations

	hints.DestructiveHint, hints.OpenWorldHint = &destructive, new(true)
	addTool(server, name, description, hints, action)
}

func inputSchema[Input any]() *jsonschema.Schema {
	schema, err := jsonschema.For[Input](nil)
	if err != nil {
		// Like mcp.AddTool, fail at registration if a Go tool definition cannot be represented.
		panic(err)
	}

	// The inferred pointer and slice types allow null, which would silently select the primary
	// repository or the default machines before the handler could distinguish it from omission.
	if secondary := schema.Properties["secondary"]; secondary != nil {
		secondary.Type, secondary.Types = "string", nil
	}

	if machines := schema.Properties["machines"]; machines != nil {
		machines.Type, machines.Types = "array", nil
	}

	if fileSystems := schema.Properties["file_systems"]; fileSystems != nil {
		fileSystems.Type, fileSystems.Types = "array", nil
	}

	return schema
}

func addTool[Input any](
	server *mcp.Server,
	name, description string,
	hints mcp.ToolAnnotations,
	query func(context.Context, Input) (any, error),
) {
	var tool mcp.Tool

	tool.Name, tool.Description, tool.Annotations = name, description, &hints
	tool.InputSchema = inputSchema[Input]()

	mcp.AddTool(
		server,
		&tool,
		func(ctx context.Context, _ *mcp.CallToolRequest, input Input) (*mcp.CallToolResult, any, error) {
			result, err := query(ctx, input)
			if err != nil {
				return nil, nil, err
			}

			// The library uses the old encoder, which writes an empty list as null.
			content, err := json.Marshal(result, json.Deterministic(true))
			if err != nil {
				return nil, nil, fmt.Errorf("encode the answer: %w", err)
			}

			return nil, jsontext.Value(content), nil
		},
	)
}
