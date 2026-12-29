package main

import (
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/inode64/virtkeep/internal/job"
	"github.com/inode64/virtkeep/internal/recovery"
)

const (
	completionName = "completion"
	// completeName is the command that the script runs with the words typed so far. The last one is the one to complete.
	completeName = "__complete"

	bashName = "bash"
	dash     = "-"
)

//go:embed virtkeep.bash
var bashCompletion string

// completionCommand prints the script that makes bash ask completeCommand what to offer.
func completionCommand(_ context.Context, arguments []string, stdout, _ io.Writer) error {
	if len(arguments) != 1 || arguments[0] != bashName {
		return fmt.Errorf(
			"%w: %s needs the name of the shell, which can only be %s",
			errUsage,
			completionName,
			bashName,
		)
	}

	return write(stdout, "%s", bashCompletion)
}

// completeCommand prints what the last of the words can be, one candidate per line. What it cannot read only takes
// candidates away.
func completeCommand(ctx context.Context, words []string, stdout io.Writer) error {
	if len(words) == 0 {
		return nil
	}

	last := len(words) - 1

	for _, candidate := range slices.Sorted(slices.Values(candidates(ctx, words[:last], words[last]))) {
		if !strings.HasPrefix(candidate, words[last]) {
			continue
		}

		err := write(stdout, "%s\n", candidate)
		if err != nil {
			return err
		}
	}

	return nil
}

func candidates(ctx context.Context, before []string, current string) []string {
	commands := synopses()
	if len(before) == 0 {
		return slices.Collect(maps.Keys(commands))
	}

	line := typedLine{
		command: before[0],
		options: optionsOf(ctx, before[0]),
		file:    "",
		pending: "",
		names:   0,
		ended:   false,
	}
	line.read(before[1:])

	name, _, assigned := strings.Cut(current, "=")

	switch {
	case line.pending != "":
		return line.values(line.pending)
	case line.ended || !strings.HasPrefix(current, dash):
	case assigned:
		found := line.values(optionName(name))
		for index, value := range found {
			found[index] = name + "=" + value
		}

		return found
	default:
		return line.optionNames(current)
	}

	found := line.arguments(commands[line.command])
	if len(found) == 0 && !line.ended {
		return line.optionNames(current)
	}

	return found
}

// synopses returns the arguments of each command as usage shows them, so that a new command needs nothing here.
func synopses() map[string][]string {
	_, list, _ := strings.Cut(usage, "\nCommands:\n")
	list, _, _ = strings.Cut(list, "\n\n")
	commands := make(map[string][]string)

	for line := range strings.Lines(list) {
		synopsis, _, _ := strings.Cut(strings.TrimSpace(line), "  ")
		name, arguments, _ := strings.Cut(synopsis, " ")
		commands[name] = strings.Fields(arguments)
	}

	return commands
}

// optionsOf reads the options of a command from its help. Each has the name of its value, or nothing if it has none.
func optionsOf(ctx context.Context, command string) map[string]string {
	var help bytes.Buffer

	options := make(map[string]string)

	// It always ends with an error, because it only shows the help.
	err := dispatch(ctx, []string{command, "-h"}, io.Discard, &help)
	if err == nil {
		return options
	}

	for line := range strings.Lines(help.String()) {
		option, found := strings.CutPrefix(strings.TrimRight(line, "\n"), "  -")
		if found {
			name, value, _ := strings.Cut(option, " ")
			options[dash+name] = value
		}
	}

	return options
}

// optionName is the name in the help of an option, which can also be typed with two dashes.
func optionName(word string) string {
	if strings.HasPrefix(word, "--") {
		return word[1:]
	}

	return word
}

// typedLine is what the words before the one to complete say.
type typedLine struct {
	options map[string]string
	command string
	// file is the configuration file, if the line names one.
	file string
	// pending is the option whose value comes next.
	pending string
	names   int
	// ended says that the next words cannot be options: they all come before the first name.
	ended bool
}

func (l *typedLine) read(words []string) {
	for index, word := range words {
		name, value, assigned := strings.Cut(word, "=")
		name = optionName(name)

		switch {
		case l.pending != "":
			l.set(l.pending, word)
			l.pending = ""
		case word == "--":
			l.names, l.ended = len(words)-index-1, true

			return
		case !strings.HasPrefix(word, dash):
			l.names, l.ended = len(words)-index, true

			return
		case assigned:
			l.set(name, value)
		case l.options[name] != "":
			l.pending = name
		}
	}
}

func (l *typedLine) set(option, value string) {
	if option == "-config" {
		l.file = value
	}
}

// optionNames writes the options with as many dashes as the word that is being typed.
func (l *typedLine) optionNames(current string) []string {
	names := slices.Collect(maps.Keys(l.options))

	if strings.HasPrefix(current, "--") {
		for index, name := range names {
			names[index] = dash + name
		}
	}

	return names
}

// arguments returns what can come after the names that the line already has. Bash completes the files by itself.
func (l *typedLine) arguments(synopsis []string) []string {
	if len(synopsis) == 0 {
		return nil
	}

	argument := synopsis[min(l.names, len(synopsis)-1)]
	repeated := strings.HasSuffix(argument, "...]")

	switch {
	case l.names >= len(synopsis) && !repeated:
		return nil
	case strings.Contains(argument, "MACHINE"):
		return l.machines()
	case argument == bashName:
		return []string{bashName}
	default:
		return nil
	}
}

func (l *typedLine) values(option string) []string {
	if l.options[option] == "" {
		return nil
	}

	switch option {
	case "-from", "-to":
		return []string{yesterday}
	case "-at":
		return []string{latest, yesterday}
	case "-format":
		return []string{recovery.FormatQCOW2, recovery.FormatRaw}
	case "-freeze":
		return []string{string(job.FreezeNever), string(job.FreezeTry), string(job.FreezeRequire)}
	case "-powered-off":
		return []string{string(job.PoweredOffFail), string(job.PoweredOffStart)}
	case "-staging":
		return []string{string(job.StagingNever), string(job.StagingAuto), string(job.StagingAlways)}
	case "-secondary":
		return l.configuration().SecondaryNames()
	default:
		return nil
	}
}

func (l *typedLine) machines() []string {
	machines := l.configuration().Machines
	names := make([]string, 0, len(machines))

	for _, machine := range machines {
		names = append(names, machine.Name)
	}

	return names
}

// configuration has no machines and no repositories when this user cannot read the file.
func (l *typedLine) configuration() *settings {
	values := newSettings(l.command, io.Discard)
	values.file = l.file

	err := values.load()
	if err != nil {
		return newSettings(l.command, io.Discard)
	}

	return values
}
