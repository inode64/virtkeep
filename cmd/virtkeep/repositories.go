package main

import (
	"context"
	"io"
	"strconv"
)

const repositoriesName = "repositories"

// Addresses, command lines and environment variables can all contain credentials.
type repositoryInfo struct {
	ProtectPending *bool  `json:"protect_pending,omitzero"`
	Name           string `json:"name,omitempty"`
	Role           string `json:"role"`
}

func (s *settings) repositories() []repositoryInfo {
	list := make([]repositoryInfo, 1, len(s.Secondaries)+1)
	list[0].Role = "primary"

	for _, name := range s.SecondaryNames() {
		protect := s.Secondaries[name].ProtectPending
		list = append(list, repositoryInfo{
			Name: name, Role: "secondary", ProtectPending: new(protect == nil || *protect),
		})
	}

	return list
}

func repositoriesCommand(_ context.Context, arguments []string, stdout, stderr io.Writer) error {
	values := newSettings(repositoriesName, stderr)
	asJSON := values.addJSON()

	err := values.parseExactly(0, arguments)
	if err != nil {
		return err
	}

	repositories := values.repositories()
	if *asJSON {
		return writeJSON(stdout, repositories)
	}

	table := newTable(stdout, "ROLE", "NAME", "PROTECT PENDING")

	for _, repository := range repositories {
		if repository.ProtectPending == nil {
			table.row(repository.Role, noValue, noValue)
		} else {
			table.row(repository.Role, repository.Name, strconv.FormatBool(*repository.ProtectPending))
		}
	}

	return table.flush()
}
