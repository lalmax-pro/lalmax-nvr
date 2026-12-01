package otaupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"
	"time"
)

const systemdBus = "org.freedesktop.systemd1"

func (s *LinuxService) unitProperties(ctx context.Context, unit, names string) (map[string]string, error) {
	out, err := s.run(ctx, "show", "--property="+names, "--", unit)
	if err != nil {
		return nil, err
	}
	props := make(map[string]string)
	for _, line := range strings.Split(string(out), "\n") {
		if key, value, ok := strings.Cut(line, "="); ok {
			props[key] = value
		}
	}
	return props, nil
}

// verifyInstallUnits checks the live system manager configuration before any
// update can mutate the executable. A custom unit must retain both boot gates.
func (s *LinuxService) verifyInstallUnits(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	managed, err := s.unitProperties(ctx, s.cfg.Unit, "Requires,After,FragmentPath,DropInPaths,NeedDaemonReload")
	if err != nil {
		return err
	}
	if !slices.Contains(strings.Fields(managed["Requires"]), s.cfg.RecoveryUnit) ||
		!slices.Contains(strings.Fields(managed["After"]), s.cfg.RecoveryUnit) {
		return errors.New("the NVR unit must require and start after its OTA recovery unit")
	}
	if err := requireManagedUnitFiles(managed); err != nil {
		return err
	}
	recovery, err := s.unitProperties(ctx, s.cfg.RecoveryUnit,
		"LoadState,ActiveState,Before,Type,User,RemainAfterExit,FragmentPath,DropInPaths,NeedDaemonReload")
	if err != nil {
		return err
	}
	if recovery["LoadState"] != "loaded" || recovery["ActiveState"] != "active" ||
		recovery["Type"] != "oneshot" || recovery["RemainAfterExit"] != "yes" || recovery["User"] != "root" ||
		!slices.Contains(strings.Fields(recovery["Before"]), s.cfg.Unit) {
		return errors.New("the active OTA recovery unit must be a root oneshot ordered before NVR")
	}
	if err := requireManagedUnitFiles(recovery); err != nil {
		return err
	}
	appObject, err := s.unitAddress(ctx, s.cfg.Unit)
	if err != nil {
		return err
	}
	guards, err := s.unitCommands(ctx, appObject, "ExecStartPreEx")
	if err != nil {
		return err
	}
	if len(guards) == 0 || !s.matchesUpdaterCommand(guards[0], "check-start") ||
		!slices.Contains(guards[0].flags, "privileged") {
		return errors.New("the NVR unit must run the updater's privileged check-start before startup")
	}
	recoveryObject, err := s.unitAddress(ctx, s.cfg.RecoveryUnit)
	if err != nil {
		return err
	}
	if err := s.requireUnconditionalRecovery(ctx, recoveryObject); err != nil {
		return err
	}
	commands, err := s.unitCommands(ctx, recoveryObject, "ExecStartEx")
	if err != nil {
		return err
	}
	if len(commands) != 1 || !s.matchesUpdaterCommand(commands[0], "recover") {
		return errors.New("the recovery unit must run the same configured updater with the recover command")
	}
	return nil
}

func requireManagedUnitFiles(props map[string]string) error {
	if props["NeedDaemonReload"] != "no" || props["FragmentPath"] == "" {
		return errors.New("reload systemd with the installed OTA units first")
	}
	files := append([]string{props["FragmentPath"]}, strings.Fields(props["DropInPaths"])...)
	for _, file := range files {
		if err := requireRootPath(file, false); err != nil {
			return fmt.Errorf("OTA systemd unit files: %w", err)
		}
	}
	return nil
}

type systemdCommand struct {
	path  string
	args  []string
	flags []string
}

func (s *LinuxService) matchesUpdaterCommand(command systemdCommand, action string) bool {
	if command.path != s.cfg.updaterProgram || len(command.args) < 2 ||
		command.args[0] != s.cfg.updaterProgram || command.args[1] != action ||
		slices.Contains(command.flags, "ignore-failure") || slices.Contains(command.flags, "via-shell") {
		return false
	}
	switch len(command.args) {
	case 2:
		return s.cfg.settingsPath == DefaultLinuxConfig
	case 3:
		return command.args[2] == "--config="+s.cfg.settingsPath || command.args[2] == "-config="+s.cfg.settingsPath
	case 4:
		return (command.args[2] == "--config" || command.args[2] == "-config") && command.args[3] == s.cfg.settingsPath
	default:
		return false
	}
}

// busctl represents the documented D-Bus command tuple as typed JSON. This
// avoids relying on systemctl's human-readable formatting of process arrays.
func (s *LinuxService) unitAddress(ctx context.Context, unit string) (string, error) {
	out, err := s.bus(ctx, "call", systemdBus, "/org/freedesktop/systemd1", systemdBus+".Manager", "GetUnit", "s", unit)
	if err != nil {
		return "", err
	}
	var object struct {
		Type string   `json:"type"`
		Data []string `json:"data"`
	}
	if len(out) > 64<<10 || json.Unmarshal(out, &object) != nil || object.Type != "o" ||
		len(object.Data) != 1 || !strings.HasPrefix(object.Data[0], "/org/freedesktop/systemd1/unit/") {
		return "", errors.New("systemd returned an invalid unit address")
	}
	return object.Data[0], nil
}

func (s *LinuxService) requireUnconditionalRecovery(ctx context.Context, address string) error {
	out, err := s.bus(ctx, "get-property", systemdBus, address, systemdBus+".Unit", "Conditions", "Asserts")
	if err != nil {
		return err
	}
	if len(out) > 64<<10 {
		return errors.New("systemd recovery conditions are too large")
	}
	decoder := json.NewDecoder(strings.NewReader(string(out)))
	for range 2 {
		var result struct {
			Type string            `json:"type"`
			Data []json.RawMessage `json:"data"`
		}
		if decoder.Decode(&result) != nil || result.Type != "a(sbbsi)" || result.Data == nil || len(result.Data) != 0 {
			return errors.New("the OTA recovery unit must not be conditional")
		}
	}
	if decoder.Decode(new(any)) != io.EOF {
		return errors.New("systemd returned invalid recovery conditions")
	}
	return nil
}

func (s *LinuxService) unitCommands(ctx context.Context, address, property string) ([]systemdCommand, error) {
	out, err := s.bus(ctx, "get-property", systemdBus, address, systemdBus+".Service", property)
	if err != nil {
		return nil, err
	}
	return decodeUnitCommands(out)
}

func decodeUnitCommands(data []byte) ([]systemdCommand, error) {
	var result struct {
		Type string              `json:"type"`
		Data [][]json.RawMessage `json:"data"`
	}
	const signature = "a(sasasttttuii)"
	if len(data) > 64<<10 || json.Unmarshal(data, &result) != nil || result.Type != signature {
		return nil, errors.New("systemd did not expose inspectable OTA command properties")
	}
	var commands []systemdCommand
	for _, row := range result.Data {
		var c systemdCommand
		if len(row) != 10 || json.Unmarshal(row[0], &c.path) != nil ||
			json.Unmarshal(row[1], &c.args) != nil || json.Unmarshal(row[2], &c.flags) != nil {
			return nil, errors.New("systemd returned malformed OTA command metadata")
		}
		commands = append(commands, c)
	}
	return commands, nil
}

func runBusctl(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "/usr/bin/busctl", append([]string{"--system", "--json=short"}, args...)...)
	cmd.Env = []string{"LANG=C", "LC_ALL=C", "PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("inspect systemd OTA commands using busctl: %w", err)
	}
	return out, nil
}
