package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/inode64/virtkeep/internal/config"
	"github.com/inode64/virtkeep/internal/job"
	"github.com/inode64/virtkeep/internal/region"
	"github.com/inode64/virtkeep/internal/restic"
	"github.com/inode64/virtkeep/internal/retention"
)

const (
	defaultTimeout = 24 * time.Hour
	// One backup a day, with some margin.
	defaultMaxAge              = 26 * time.Hour
	defaultReserve config.Size = 1 << 30
	// The changes of a day usually fit, and a full backup of a large machine does not.
	defaultStaging config.Size = 16 << 30
)

// The backups and the maintenance of the same repository wait for each other this long.
const lockLimit = 30 * time.Minute

// resticProgram is also the name of the option that replaces it.
const resticProgram = "restic"

// These options also replace the policies of individual machines.
const (
	regionSizeOption = "region-size"
	stagingOption    = "staging"
)

var errEmptyOption = errors.New("the value cannot be empty")

// settings joins the default values, the configuration file and the options of a command.
type settings struct {
	*config.Config

	flags *flag.FlagSet
	// file is the configuration file that was read, if there is one.
	file string
	// secondary replaces the main repository.
	secondary string
	// compare makes this backup read the whole machines.
	compare bool
}

func newSettings(command string, stderr io.Writer) *settings {
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(stderr)

	values := &settings{flags: flags, file: "", Config: defaults(), compare: false, secondary: ""}
	flags.Func("config", "configuration `file` (default "+defaultFile()+", if it exists)", nonEmpty(&values.file))
	flags.StringVar(&values.Restic.Command, resticProgram, values.Restic.Command, "restic `command`")

	return values
}

func defaults() *config.Config {
	runtime, uri, state, tpm := "/run", "qemu:///system", "/var/lib/virtkeep", "/var/lib/libvirt/swtpm"

	if os.Geteuid() != 0 {
		runtime = cmp.Or(os.Getenv("XDG_RUNTIME_DIR"), "/run/user/"+strconv.Itoa(os.Getuid()))
		uri = "qemu:///session"
		state = filepath.Join(runtime, "virtkeep")
		tpm = filepath.Join(userDirectory(), "libvirt", "qemu", "swtpm")
	}

	return &config.Config{
		Restic: config.Restic{
			Environment: nil, Command: resticProgram, Repository: "", PasswordFile: "", PasswordCommand: "",
			Rotation: nil, ProtectPending: nil, UploadLimit: nil, DownloadLimit: nil,
		},
		Libvirt: config.Libvirt{
			URI: uri, Socket: filepath.Join(runtime, "libvirt", "virtqemud-sock"), TPMDirectory: tpm,
		},
		ExcludeMachines: nil,
		Discover:        nil,
		Machines:        nil, Notifiers: nil, Healthchecks: nil, Secondaries: nil, Retention: retention.Policy{},
		Backup: config.Backup{
			Directory: state, RegionSize: config.Size(region.DefaultSize), ScratchReserve: defaultReserve,
			Timeout: defaultTimeout, MaxAge: defaultMaxAge, Freeze: job.FreezeTry,
			PoweredOff: job.PoweredOffFail, FreezeEvery: 0, CompareEvery: 0,
			Staging: job.StagingAuto, StagingLimit: defaultStaging, Parallel: 1, ParallelFull: 1,
			Hooks: job.Hooks{},
		},
	}
}

func defaultFile() string {
	directory := "/etc"
	if os.Geteuid() != 0 {
		directory = userDirectory()
	}

	return filepath.Join(directory, "virtkeep", "virtkeep.yaml")
}

// userDirectory returns the directory that the session daemon of libvirt also uses for its configuration. Without the
// variables, both look for the home of the user. It is never relative: the current directory can belong to others.
func userDirectory() string {
	directory, err := os.UserConfigDir()
	if err == nil {
		return directory
	}

	account, err := user.Current()
	if err != nil {
		return "/.config"
	}

	return filepath.Join(string(filepath.Separator), account.HomeDir, ".config")
}

func (s *settings) addLibvirt() {
	s.flags.StringVar(&s.Libvirt.Socket, "socket", s.Libvirt.Socket, "`socket` of the libvirt daemon")
	s.flags.StringVar(&s.Libvirt.URI, "connect", s.Libvirt.URI, "libvirt connection `URI`")
	s.flags.StringVar(&s.Libvirt.TPMDirectory, "tpm-directory", s.Libvirt.TPMDirectory,
		"`directory` where libvirt keeps the state of the emulated TPMs")
}

func (s *settings) addSecondary() {
	s.flags.Func("secondary", "use the secondary repository with this `name`", nonEmpty(&s.secondary))
}

// An empty shell expansion must not redirect maintenance to the default repository.
func nonEmpty[T ~string](destination *T) func(string) error {
	return func(value string) error {
		if value == "" {
			return errEmptyOption
		}

		*destination = T(value)

		return nil
	}
}

func (s *settings) addBackup() {
	s.flags.StringVar(&s.Backup.Directory, "directory", s.Backup.Directory,
		"working `directory`, with room for the scratch files")
	s.flags.TextVar(&s.Backup.RegionSize, regionSizeOption, s.Backup.RegionSize, "`size` of each stored region")
	s.flags.TextVar(&s.Backup.ScratchReserve, "scratch-reserve", s.Backup.ScratchReserve,
		"abandon the backup when the working directory has less free space than this `size`")
	s.flags.TextVar(&s.Backup.Freeze, "freeze", s.Backup.Freeze,
		"freeze the guest at the instant of the backup: never, `try` or require, if the machine does not say it")
	s.flags.TextVar(&s.Backup.PoweredOff, "powered-off", s.Backup.PoweredOff,
		"what to do with a machine that is off: `fail`, or start it in pause during its backup")
	s.flags.TextVar(&s.Backup.Staging, stagingOption, s.Backup.Staging,
		"copy the changes to the working directory before storing them: never, `auto` or always")
	s.flags.TextVar(&s.Backup.StagingLimit, "staging-limit", s.Backup.StagingLimit,
		"with auto, do not copy more than this `size`")
	s.flags.DurationVar(&s.Backup.Timeout, "timeout", s.Backup.Timeout,
		"abandon the backup of a machine after this `time`")
	s.flags.BoolVar(&s.compare, "compare", false,
		"read the whole machines, to prove that every change since the previous backup was recorded")
	s.flags.IntVar(&s.Backup.Parallel, "parallel", s.Backup.Parallel,
		"back up this `number` of machines at the same time")
	s.flags.IntVar(&s.Backup.ParallelFull, "parallel-full", s.Backup.ParallelFull,
		"make this `number` of full backups at the same time")
}

// parse reads the options twice: the first time they say which file to read, and the second one they replace what the
// file sets.
func (s *settings) parse(arguments []string) error {
	err := s.parseOptions(arguments)
	if err != nil {
		return err
	}

	// Loading the file can mask a relative option until the second parse, after the file passed validation.
	err = s.ValidatePaths()
	if err != nil {
		return fmt.Errorf("%w: %w", errUsage, err)
	}

	err = s.load()
	if err != nil {
		return err
	}

	err = s.parseOptions(arguments)
	if err != nil {
		return err
	}

	err = s.Backup.Validate()
	if err != nil {
		return fmt.Errorf("%w: %w", errUsage, err)
	}

	// With a zero threshold the scratch monitor could never stop a backup before guest writes fail.
	if s.Backup.ScratchReserve == 0 && (s.flags.Name() == backupName || s.flags.Name() == doctorName) {
		return fmt.Errorf("%w: the scratch reserve must be positive", errUsage)
	}

	return s.applyOverrides()
}

func (s *settings) applyOverrides() error {
	s.flags.Visit(func(option *flag.Flag) {
		switch option.Name {
		case regionSizeOption:
			for index := range s.Machines {
				s.Machines[index].RegionSize = nil
			}
		case stagingOption:
			for index := range s.Machines {
				s.Machines[index].Staging = ""
			}
		case resticProgram:
			for name, secondary := range s.Secondaries {
				secondary.Command = ""
				s.Secondaries[name] = secondary
			}
		}
	})

	if s.secondary == "" {
		return nil
	}

	return s.useSecondary(s.secondary)
}

func (s *settings) useSecondary(name string) error {
	secondary, found := s.Secondary(name)
	if !found {
		return fmt.Errorf("%w: the configuration has no secondary repository called %q", errUsage, name)
	}

	s.secondary = name
	s.Restic = secondary

	return nil
}

// addText adds an option that changes what the command does, so an empty value is a mistake.
func (s *settings) addText(name, usage string) *string {
	text := new(string)
	s.flags.Func(name, usage, nonEmpty(text))

	return text
}

// addList adds an option that can be repeated. The options are read twice, before and after the configuration file, but
// each value counts once.
func (s *settings) addList(name, usage string) *[]string {
	list := new([]string)

	s.flags.Func(name, usage, func(value string) error {
		if value == "" {
			return errEmptyOption
		}

		if !slices.Contains(*list, value) {
			*list = append(*list, value)
		}

		return nil
	})

	return list
}

func (s *settings) parseOptions(arguments []string) error {
	return parseFlags(s.flags, arguments)
}

func parseFlags(flags *flag.FlagSet, arguments []string) error {
	err := flags.Parse(arguments)
	if errors.Is(err, flag.ErrHelp) {
		return flag.ErrHelp
	}

	if err != nil {
		return fmt.Errorf("%w: %w", errUsage, err)
	}

	return nil
}

// load reads the configuration file. Only the default one can be missing.
func (s *settings) load() error {
	optional := s.file == ""
	path := cmp.Or(s.file, defaultFile())

	err := s.Load(path)
	if optional && errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("load the configuration: %w", err)
	}

	s.file = path

	return nil
}

// parseExactly requires a number of arguments. It is for the commands that do not accept a list of machines.
func (s *settings) parseExactly(count int, arguments []string) error {
	err := s.parse(arguments)
	if err != nil {
		return err
	}

	// The last one is usually a directory, and an empty one would be the current directory.
	if s.flags.NArg() != count || count != 0 && s.flags.Arg(count-1) == "" {
		return fmt.Errorf("%w: %s needs %d arguments", errUsage, s.flags.Name(), count)
	}

	return nil
}

func (s *settings) repository() *restic.Repository { return openRepository(s.Restic) }

func openRepository(values config.Restic) *restic.Repository {
	repository := restic.New(values.Command, values.Environ(os.Environ()))
	repository.Limit(perSecond(values.UploadLimit), perSecond(values.DownloadLimit))

	if values.Rotation != nil {
		repository.UseMedium(&values.Rotation.Medium)
	}

	return repository
}

func perSecond(limit *config.Size) uint64 {
	if limit == nil {
		return 0
	}

	return uint64(*limit)
}

// openShared returns a repository whose commands wait for the other programs that use it.
func openShared(values config.Restic) *restic.Repository {
	repository := openRepository(values)
	repository.WaitForLock(lockLimit)

	return repository
}

// awaitRepository returns a repository for the commands that read a whole backup: with a lock, nobody can delete it
// meanwhile. Somebody is looking at them, and restic does not tell that it waits.
func (s *settings) awaitRepository(ctx context.Context, logger *slog.Logger) (*restic.Repository, error) {
	err := s.repository().Check(ctx)

	switch {
	case restic.Locked(err):
		logger.WarnContext(ctx, "waiting for the repository, which another program has locked", "limit", lockLimit,
			"lock", oneLine(err))
	case err != nil:
		return nil, fmt.Errorf("open the repository: %w", err)
	}

	return openShared(s.Restic), nil
}

// oneLine keeps all that restic says of a lock. The program that made it may no longer exist, and then somebody has to
// remove it.
func oneLine(err error) string {
	return strings.ReplaceAll(err.Error(), "\n", "; ")
}

// openUnlocked returns a repository for the commands that only read a little. A check can take hours, and they do not
// have to wait for it. If a prune deletes meanwhile what they need, they fail: restic never gives other content.
func openUnlocked(values config.Restic) *restic.Repository {
	repository := openRepository(values)
	repository.SkipLock()

	return repository
}

func hostName() (string, error) {
	name, err := os.Hostname()
	if err != nil {
		return "", fmt.Errorf("get the host name: %w", err)
	}

	return name, nil
}
