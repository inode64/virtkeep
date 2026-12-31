// Package config reads the configuration file.
package config

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/inode64/virtkeep/internal/capture"
	"github.com/inode64/virtkeep/internal/healthchecks"
	"github.com/inode64/virtkeep/internal/hypervisor"
	"github.com/inode64/virtkeep/internal/job"
	"github.com/inode64/virtkeep/internal/notify"
	"github.com/inode64/virtkeep/internal/restic"
	"github.com/inode64/virtkeep/internal/retention"
)

const (
	repositoryVariable = "RESTIC_REPOSITORY"
	passwordVariable   = "RESTIC_PASSWORD"

	// The group can read the file, but not change it, and nobody else has access.
	forbiddenMode fs.FileMode = 0o027

	// A smaller region would create too many files for restic.
	minRegionSize Size = 64 << 10

	includeKey = "include"
	excludeKey = "exclude"
)

var (
	errEmptyInclude   = errors.New("include needs at least one disk")
	errDiskTarget     = errors.New("invalid or repeated disk target")
	errInvalid        = errors.New("invalid configuration")
	errNegativeFreeze = errors.New("the time between freezes is negative")
	errNegativeAge    = errors.New("the maximum age is negative")
	errMode           = errors.New(
		"the file can contain passwords and choose commands, so it must not be accessible to " +
			"other users nor writable by its group; run chmod 640 on it",
	)
)

// Config contains every setting.
type Config struct {
	// Healthchecks holds the ping addresses of the checks of the commands that do not work on a single machine.
	Healthchecks map[string]string `yaml:"healthchecks"`
	// Notifiers are the channels that receive the warnings, by name.
	Notifiers map[string]notify.Channel `yaml:"notifiers"`
	// Secondaries are the repositories that receive a copy of the backups, by name. See Secondary.
	Secondaries     map[string]Restic `yaml:"secondaries"`
	Discover        *Discover         `yaml:"discover"`
	Libvirt         Libvirt           `yaml:"libvirt"`
	Restic          Restic            `yaml:"restic"`
	ExcludeMachines []string          `yaml:"exclude_machines"`
	Machines        []Machine         `yaml:"machines"`
	Backup          Backup            `yaml:"backup"`
	// Retention is the general one. Nothing is deleted without it.
	Retention retention.Policy `yaml:"retention"`
}

// Restic selects the repository. What is not set comes from the environment.
type Restic struct {
	Rotation *Rotation `yaml:"rotation"`
	// Environment holds other variables of restic, such as the credentials of a remote repository.
	Environment map[string]string `yaml:"environment"`
	// Only a secondary can opt out of holding backups on the primary.
	ProtectPending *bool `yaml:"protect_pending"`
	// UploadLimit and DownloadLimit are bytes per second for each process. Zero means that there is no limit, also for
	// a secondary repository when the main one has it.
	UploadLimit     *Size  `yaml:"upload_limit"`
	DownloadLimit   *Size  `yaml:"download_limit"`
	Command         string `yaml:"command"`
	Repository      string `yaml:"repository"`
	PasswordFile    string `yaml:"password_file"`
	PasswordCommand string `yaml:"password_command"`
}

// Libvirt selects the daemon.
type Libvirt struct {
	URI          string `yaml:"uri"`
	Socket       string `yaml:"socket"`
	TPMDirectory string `yaml:"tpm_directory"`
}

// Backup contains the limits of every backup.
type Backup struct {
	Hooks job.Hooks `yaml:"hooks"`
	// Directory holds the scratch files, among others.
	Directory string `yaml:"directory"`
	// Freeze says if the file systems of the guest are frozen at the instant of the backup.
	Freeze job.Freeze `yaml:"freeze"`
	// PoweredOff says if the machines that are off are started, without running, to back them up.
	PoweredOff job.PoweredOff `yaml:"powered_off"`
	// Staging says if the changes are copied to the directory before restic stores them.
	Staging        job.Staging   `yaml:"staging"`
	StagingLimit   Size          `yaml:"staging_limit"`
	RegionSize     Size          `yaml:"region_size"`
	ScratchReserve Size          `yaml:"scratch_reserve"`
	Timeout        time.Duration `yaml:"timeout"`
	FreezeEvery    time.Duration `yaml:"freeze_every"`
	// CompareEvery is how often a backup reads the whole machine and not only its changes. Zero means never.
	CompareEvery time.Duration `yaml:"compare_every"`
	// MaxAge is the time after which a machine without a new backup is reported.
	MaxAge time.Duration `yaml:"max_age"`
	// Parallel is how many machines are backed up at the same time, and ParallelFull how many of them can be read whole.
	Parallel     int `yaml:"parallel"`
	ParallelFull int `yaml:"parallel_full"`
}

// Machine is a virtual machine to back up.
type Machine struct {
	// Retention replaces the whole general one. An empty one keeps every backup.
	Retention   *retention.Policy `yaml:"retention"`
	FreezeEvery *time.Duration    `yaml:"freeze_every"`
	RegionSize  *Size             `yaml:"region_size"`
	Hooks       job.Hooks         `yaml:"hooks"`

	Name string `yaml:"name"`
	// Healthchecks is the ping address of the check that receives the result of every backup.
	Healthchecks string `yaml:"healthchecks"`
	// Empty policies inherit the backup settings.
	Freeze     job.Freeze               `yaml:"freeze"`
	PoweredOff job.PoweredOff           `yaml:"powered_off"`
	Staging    job.Staging              `yaml:"staging"`
	Disks      hypervisor.DiskSelection `yaml:",inline"`
	// MaxAge replaces the general one.
	MaxAge time.Duration `yaml:"max_age"`
}

// Load replaces the settings that the file contains.
func (c *Config) Load(path string) error {
	file, err := os.Open(path) //nolint:gosec // The administrator chooses the file.
	if err != nil {
		return fmt.Errorf("open the configuration: %w", err)
	}

	data, err := read(file)

	err = errors.Join(err, file.Close())
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}

	err = c.decode(data)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}

	return nil
}

// BackupMachines keeps configuration order by default and argument order for an explicit selection.
func (c *Config) BackupMachines(names []string) []Machine {
	if len(names) == 0 {
		return c.Machines
	}

	selected := make([]Machine, 0, len(names))
	positions := make(map[string]int, len(names))

	for _, name := range names {
		// Starting the same machine twice would make it compete for its own lock.
		if _, seen := positions[name]; seen {
			continue
		}

		positions[name] = len(selected)
		selected = append(selected, unconfigured(name))
	}

	for _, machine := range c.Machines {
		if index, requested := positions[machine.Name]; requested {
			selected[index] = machine
		}
	}

	return selected
}

// Machine returns the settings of a machine. One that is not configured has none.
func (c *Config) Machine(name string) Machine {
	if index := c.machineIndex(name); index >= 0 {
		return c.Machines[index]
	}

	return unconfigured(name)
}

func unconfigured(name string) Machine {
	return Machine{
		Name:         name,
		Disks:        hypervisor.DiskSelection{},
		Hooks:        job.Hooks{},
		MaxAge:       0,
		Healthchecks: "",
		Freeze:       "",
		PoweredOff:   "",
		Staging:      "",
		Retention:    nil,
		RegionSize:   nil,
		FreezeEvery:  nil,
	}
}

// Configured reports whether the file lists the machine.
func (c *Config) Configured(name string) bool {
	return c.machineIndex(name) >= 0
}

// ProtectsPending reports whether the primary must keep backups until this secondary receives them.
func (r Restic) ProtectsPending() bool {
	return r.ProtectPending == nil || *r.ProtectPending
}

// SecondaryNames returns the secondary repositories in the order used for checks and replication.
func (c *Config) SecondaryNames() []string {
	return slices.Sorted(maps.Keys(c.Secondaries))
}

// Secondary returns the settings of a secondary repository. What it does not set is as in the main one.
func (c *Config) Secondary(name string) (Restic, bool) {
	secondary, found := c.Secondaries[name]
	if !found {
		return Restic{}, false
	}

	environment := maps.Clone(c.Restic.Environment)
	if environment == nil {
		environment = make(map[string]string, len(secondary.Environment))
	}

	maps.Copy(environment, secondary.Environment)

	secondary.Environment = environment
	secondary.Command = cmp.Or(secondary.Command, c.Restic.Command)
	secondary.UploadLimit = cmp.Or(secondary.UploadLimit, c.Restic.UploadLimit)
	secondary.DownloadLimit = cmp.Or(secondary.DownloadLimit, c.Restic.DownloadLimit)

	if secondary.PasswordFile == "" && secondary.PasswordCommand == "" {
		secondary.PasswordFile, secondary.PasswordCommand = c.Restic.PasswordFile, c.Restic.PasswordCommand
	}

	return secondary, true
}

// ValidatePaths rejects relative paths, because the working directory depends on who starts the program. An empty one
// becomes relative as soon as the name of a file is added to it.
func (c *Config) ValidatePaths() error {
	return errors.Join(
		requireAbsolute("libvirt.socket", c.Libvirt.Socket),
		requireAbsolute("libvirt.tpm_directory", c.Libvirt.TPMDirectory),
		requireAbsolute("backup.directory", c.Backup.Directory),
	)
}

func read(file *os.File) ([]byte, error) {
	information, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("inspect the file: %w", err)
	}

	if information.Mode()&forbiddenMode != 0 {
		return nil, fmt.Errorf("%w: its mode is %04o", errMode, information.Mode().Perm())
	}

	data, err := io.ReadAll(file)
	if err != nil {
		return nil, fmt.Errorf("read the file: %w", err)
	}

	return data, nil
}

func (c *Config) machineIndex(name string) int {
	return slices.IndexFunc(c.Machines, func(machine Machine) bool { return machine.Name == name })
}

func (c *Config) decode(data []byte) error {
	libvirt, directory := c.Libvirt, c.Backup.Directory

	err := yaml.Load(data, c, yaml.WithKnownFields())
	if err != nil {
		return fmt.Errorf("%w: %w", errInvalid, err)
	}

	// An empty path keeps the default, as a key without a value does.
	c.Libvirt.Socket = cmp.Or(c.Libvirt.Socket, libvirt.Socket)
	c.Libvirt.TPMDirectory = cmp.Or(c.Libvirt.TPMDirectory, libvirt.TPMDirectory)
	c.Backup.Directory = cmp.Or(c.Backup.Directory, directory)

	err = requireValues(data)
	if err != nil {
		return err
	}

	return errors.Join(
		c.ValidatePaths(),
		c.Restic.validate(),
		c.Restic.validateRotation(),
		c.validateDiscover(),
		validateMachines(c.Machines, c.ExcludeMachines),
		validateNotifiers(c.Notifiers),
		validateChecks(c.Healthchecks),
		c.validateRetention(),
		c.validateSecondaries(),
	)
}

// A key followed only by comments decodes like an absent key. That could delete wanted backups or copy extra disks.
func requireValues(data []byte) error {
	var written struct {
		Backup      map[string]any   `yaml:"backup"`
		Discover    map[string]any   `yaml:"discover"`
		Restic      map[string]any   `yaml:"restic"`
		Retention   map[string]any   `yaml:"retention"`
		Secondaries map[string]any   `yaml:"secondaries"`
		Machines    []map[string]any `yaml:"machines"`
	}

	// Omission keeps these collections empty. An explicit null clears them to nil.
	written.Backup = map[string]any{}
	written.Discover = map[string]any{}
	written.Restic = map[string]any{}
	written.Machines = []map[string]any{}
	written.Secondaries = map[string]any{}

	err := yaml.Load(data, &written)
	if err != nil {
		return fmt.Errorf("%w: %w", errInvalid, err)
	}

	err = errors.Join(
		requireDiscoverValues(written.Discover),
		requireBackupValues(written.Backup),
		requireResticValues(written.Restic),
		requireRetentionValues(written.Retention),
		requireSecondariesMap(written.Secondaries),
		requireMachinesList(written.Machines),
	)

	return err
}

func requireSecondariesMap(secondaries map[string]any) error {
	if secondaries == nil {
		return fmt.Errorf(
			"%w: secondaries has no value: omit the key or write {} for no secondary repositories",
			errInvalid,
		)
	}

	return nil
}

func requireMachinesList(machines []map[string]any) error {
	if machines == nil {
		return fmt.Errorf(
			"%w: machines has no value: omit the key or write [] for all machines during maintenance",
			errInvalid,
		)
	}

	for _, machine := range machines {
		err := requireMachineValues(machine)
		if err != nil {
			return err
		}
	}

	return nil
}

// A null policy or limit would clear the default to zero and silently disable protection.
func requireBackupValues(options map[string]any) error {
	for _, key := range []string{
		"freeze", "powered_off", "staging", "region_size", "scratch_reserve", "staging_limit",
		"timeout", "freeze_every", "compare_every", "max_age", "parallel", "parallel_full",
	} {
		if value, found := options[key]; found && value == nil {
			return fmt.Errorf("%w: backup.%s needs a value", errInvalid, key)
		}
	}

	return requireHooksValues("backup", options)
}

func requireHooksValues(scope string, container map[string]any) error {
	raw, found := container["hooks"]
	if !found {
		return nil
	}

	hooks, ok := raw.(map[string]any)
	if !ok {
		return fmt.Errorf("%w: %s.hooks needs a value", errInvalid, scope)
	}

	for _, phase := range [...]string{"pre", "post"} {
		value, present := hooks[phase]
		if !present {
			continue
		}

		hook, ok := value.(map[string]any)
		if !ok {
			return fmt.Errorf("%w: %s.hooks.%s needs a value", errInvalid, scope, phase)
		}

		if command, hasCmd := hook["command"]; hasCmd {
			err := checkHookCommand(scope, phase, command)
			if err != nil {
				return err
			}
		}

		if timeout, hasTimeout := hook["timeout"]; hasTimeout && timeout == nil {
			return fmt.Errorf("%w: %s.hooks.%s.timeout needs a value", errInvalid, scope, phase)
		}
	}

	return nil
}

func checkHookCommand(scope, phase string, value any) error {
	if value == nil {
		return fmt.Errorf("%w: %s.hooks.%s.command needs a value", errInvalid, scope, phase)
	}

	items, ok := value.([]any)
	if !ok {
		return fmt.Errorf("%w: %s.hooks.%s.command must be a list", errInvalid, scope, phase)
	}

	for _, item := range items {
		if item == nil {
			return fmt.Errorf("%w: %s.hooks.%s.command contains a null entry", errInvalid, scope, phase)
		}
	}

	return nil
}

// An empty destination must not redirect maintenance to a repository inherited from the environment.
func requireResticValues(options map[string]any) error {
	if options == nil {
		return fmt.Errorf("%w: restic has no value: omit the key or write {} to use the environment", errInvalid)
	}

	if value, found := options["repository"]; found && (value == nil || value == "") {
		return fmt.Errorf("%w: restic.repository needs a value: omit the key to use the environment", errInvalid)
	}

	if value, found := options["rotation"]; found && value == nil {
		return fmt.Errorf("%w: rotation needs a mount and authorized repository IDs", errInvalid)
	}

	return nil
}

func requireMachineValues(machine map[string]any) error {
	if machine == nil {
		return fmt.Errorf("%w: machines contains a null entry", errInvalid)
	}

	for _, key := range []string{"freeze", "powered_off", "staging", "region_size", "freeze_every", "max_age"} {
		if value, found := machine[key]; found && value == nil {
			return fmt.Errorf("%w: machine %v: %s needs a value", errInvalid, machine["name"], key)
		}
	}

	err := requireHooksValues(fmt.Sprintf("machine %v", machine["name"]), machine)
	if err != nil {
		return err
	}

	err = checkDiskLists(machine)
	if err != nil {
		return err
	}

	value, found := machine["retention"]
	if !found {
		return nil
	}

	policy, ok := value.(map[string]any)
	if !ok {
		return fmt.Errorf("%w: the retention of the machine %v has no value: write {} to keep every backup, or "+
			"delete it to use the general one", errInvalid, machine["name"])
	}

	err = requireRetentionValues(policy)
	if err != nil {
		return fmt.Errorf("machine %v: %w", machine["name"], err)
	}

	return nil
}

// A null count or salvage window decodes as zero and could silently disable protection.
func requireRetentionValues(policy map[string]any) error {
	for key, value := range policy {
		if value == nil {
			return fmt.Errorf("%w: retention.%s needs a value", errInvalid, key)
		}
	}

	return nil
}

func checkDiskLists(machine map[string]any) error {
	for _, option := range []string{includeKey, excludeKey} {
		value, found := machine[option]
		if !found {
			continue
		}

		err := validateTargets(option, value)
		if err != nil {
			return fmt.Errorf("%w: machine %v: %s: %w", errInvalid, machine["name"], option, err)
		}
	}

	return nil
}

// Check the characters of libvirt disk targets without tying the configuration to a list of buses.
var diskTarget = regexp.MustCompile(`^(ioemu:)?[a-zA-Z0-9_]+$`)

// YAML drops null entries when decoding into []string. Check the original list so no target disappears silently.
func validateTargets(option string, value any) error {
	targets, ok := value.([]any)
	if !ok {
		return errDiskTarget
	}

	if option == includeKey && len(targets) == 0 {
		return errEmptyInclude
	}

	seen := make(map[string]bool, len(targets))
	for _, target := range targets {
		name, ok := target.(string)
		if !ok || !diskTarget.MatchString(name) || seen[name] {
			return fmt.Errorf("%w: %q", errDiskTarget, name)
		}

		seen[name] = true
	}

	return nil
}

func (c *Config) validateSecondaries() error {
	if c.Restic.ProtectPending != nil {
		return fmt.Errorf("%w: protect_pending is only for secondary repositories", errInvalid)
	}

	var failures []error

	for _, name := range c.SecondaryNames() {
		err := c.Secondaries[name].validate()
		if c.Secondaries[name].Rotation != nil {
			err = errors.Join(err, fmt.Errorf("%w: rotation only applies to the primary", errInvalid))
		}

		if name == "" || c.Secondaries[name].Repository == "" {
			err = errors.Join(err, fmt.Errorf("%w: it needs a name and a repository", errInvalid))
		}

		if err != nil {
			failures = append(failures, fmt.Errorf("secondary %q: %w", name, err))
		}
	}

	return errors.Join(failures...)
}

func (c *Config) validateRetention() error {
	err := c.Retention.Validate()
	if err != nil {
		return fmt.Errorf("%w: %w", errInvalid, err)
	}

	return nil
}

// The names of the commands that can have a check.
const (
	Consolidate = "consolidate"
	Prune       = "prune"
	Verify      = "verify"
	Replicate   = "replicate"
)

func validateChecks(checks map[string]string) error {
	for command, address := range checks {
		if !slices.Contains([]string{Consolidate, Prune, Verify, Replicate}, command) {
			return fmt.Errorf("%w: healthchecks has an unknown command, %s", errInvalid, command)
		}

		err := healthchecks.Validate(address)
		if err != nil {
			return fmt.Errorf("%w: healthchecks of %s: %w", errInvalid, command, err)
		}
	}

	return nil
}

func validateNotifiers(channels map[string]notify.Channel) error {
	var failures []error

	for _, name := range slices.Sorted(maps.Keys(channels)) {
		err := channels[name].Validate()
		if err != nil {
			failures = append(failures, fmt.Errorf("%w: notifier %s: %w", errInvalid, name, err))
		}
	}

	return errors.Join(failures...)
}

func requireAbsolute(key, path string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("%w: %s must be an absolute path", errInvalid, key)
	}

	return nil
}

// Environ adds the settings to the environment of restic. They win over the variables that already exist, because a
// backup that goes to another repository by mistake breaks the series of incremental ones.
func (r Restic) Environ(base []string) []string {
	environment := slices.Clone(base)

	if r.Repository != "" {
		environment = replace(environment, repositoryVariable, repositoryVariable+"="+r.Repository)
	}

	if r.PasswordFile != "" {
		environment = replace(environment, passwordVariable, passwordVariable+"_FILE="+r.PasswordFile)
	}

	if r.PasswordCommand != "" {
		environment = replace(environment, passwordVariable, passwordVariable+"_COMMAND="+r.PasswordCommand)
	}

	for name, value := range r.Environment {
		environment = append(environment, name+"="+value)
	}

	return environment
}

func (r Restic) validate() error {
	if r.PasswordFile != "" && r.PasswordCommand != "" {
		return fmt.Errorf("%w: password_file and password_command are exclusive", errInvalid)
	}

	if r.PasswordFile != "" {
		err := requireAbsolute("password_file", r.PasswordFile)
		if err != nil {
			return err
		}
	}

	if path, local := restic.LocalPath(r.Repository); local {
		err := requireAbsolute("the path of the repository", path)
		if err != nil {
			return err
		}
	}

	for name := range r.Environment {
		if name == "" || strings.Contains(name, "=") {
			// The name is not shown: in this mistake it contains the value, which can be a password.
			return fmt.Errorf("%w: the environment must be written as NAME: value, without =", errInvalid)
		}

		if strings.HasPrefix(name, repositoryVariable) || strings.HasPrefix(name, passwordVariable) {
			return fmt.Errorf("%w: the environment cannot set %s, which has its own setting", errInvalid, name)
		}
	}

	return nil
}

// Validate checks the values that the command line can also set.
func (b Backup) Validate() error {
	err := validateRegionSize(b.RegionSize)
	if err != nil {
		return err
	}

	if b.Timeout <= 0 {
		return fmt.Errorf("%w: the timeout must be positive", errInvalid)
	}

	if b.Parallel < 1 || b.ParallelFull < 1 {
		return fmt.Errorf("%w: at least one backup has to run at the same time", errInvalid)
	}

	if b.FreezeEvery < 0 {
		return errNegativeFreeze
	}

	if b.CompareEvery < 0 {
		return fmt.Errorf("%w: the time between comparisons is negative", errInvalid)
	}

	if b.MaxAge <= 0 {
		return fmt.Errorf("%w: the maximum age must be positive", errInvalid)
	}

	err = b.Hooks.Validate()
	if err != nil {
		return fmt.Errorf("%w: %w", errInvalid, err)
	}

	return nil
}

func validateRegionSize(size Size) error {
	if size < minRegionSize || size > capture.MaxRead {
		return fmt.Errorf("%w: the region size must be between %s and %s", errInvalid, minRegionSize,
			Size(capture.MaxRead))
	}

	return nil
}

func validateMachines(machines []Machine, excluded []string) error {
	seen := make(map[string]struct{}, len(machines))

	for _, name := range excluded {
		if _, exists := seen[name]; name == "" || exists {
			return fmt.Errorf("%w: empty or repeated name in exclude_machines", errInvalid)
		}

		seen[name] = struct{}{}
	}

	for _, machine := range machines {
		if machine.Name == "" {
			return fmt.Errorf("%w: a machine has no name", errInvalid)
		}

		if _, found := seen[machine.Name]; found {
			return fmt.Errorf("%w: the machine %s appears twice", errInvalid, machine.Name)
		}

		seen[machine.Name] = struct{}{}

		err := machine.validate()
		if err != nil {
			return fmt.Errorf("%w: machine %s: %w", errInvalid, machine.Name, err)
		}
	}

	return nil
}

func (m Machine) validate() error {
	if m.FreezeEvery != nil && *m.FreezeEvery < 0 {
		return errNegativeFreeze
	}

	if m.RegionSize != nil {
		err := validateRegionSize(*m.RegionSize)
		if err != nil {
			return err
		}
	}

	if m.MaxAge < 0 {
		return errNegativeAge
	}

	err := m.Hooks.Validate()
	if err != nil {
		return err
	}

	if m.Retention != nil {
		err = m.Retention.Validate()
		if err != nil {
			return fmt.Errorf("retention: %w", err)
		}
	}

	if m.Healthchecks == "" {
		return nil
	}

	err = healthchecks.Validate(m.Healthchecks)
	if err != nil {
		return fmt.Errorf("healthchecks: %w", err)
	}

	return nil
}

// replace removes all the variables that start with the prefix: restic refuses two ways of setting the same thing.
func replace(environment []string, prefix, variable string) []string {
	environment = slices.DeleteFunc(environment, func(existing string) bool {
		return strings.HasPrefix(existing, prefix)
	})

	return append(environment, variable)
}
