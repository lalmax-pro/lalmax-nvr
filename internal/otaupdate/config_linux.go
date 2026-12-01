package otaupdate

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const DefaultLinuxConfig = "/etc/lalmax-nvr/updater.json"

const defaultRecoveryUnit = "lalmax-nvr-updater-recover.service"

// LinuxConfig is the root-owned mapping between the updater and a single system unit.
// None of these paths or privileges can be supplied through the control socket.
type LinuxConfig struct {
	StateDir           string `json:"state_dir"`
	CacheDir           string `json:"cache_dir"`
	Executable         string `json:"executable"`
	Config             string `json:"config"`
	DataDir            string `json:"data_dir"`
	EncryptionKey      string `json:"encryption_key"`
	MediaConfig        string `json:"media_config"`
	TrialFile          string `json:"trial_file"`
	Socket             string `json:"socket"`
	ProbeSocket        string `json:"probe_socket"`
	Unit               string `json:"unit"`
	RecoveryUnit       string `json:"recovery_unit"`
	AppUser            string `json:"app_user"`
	ObservationSeconds int    `json:"observation_seconds"`
	appUID             uint32
	appGID             uint32
	settingsPath       string
	updaterProgram     string
}

var systemUnitName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.@-]{0,126}\.service$`)

func LoadLinuxConfig(path string) (LinuxConfig, error) {
	if os.Geteuid() != 0 || os.Getuid() != 0 {
		return LinuxConfig{}, errors.New("the independent updater must run as root")
	}
	if err := requireRootPath(path, false); err != nil {
		return LinuxConfig{}, fmt.Errorf("updater settings: %w", err)
	}
	file, err := os.Open(path)
	if err != nil {
		return LinuxConfig{}, err
	}
	defer file.Close()
	const limit = 16 << 10
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return LinuxConfig{}, err
	}
	if len(data) > limit {
		return LinuxConfig{}, errors.New("updater settings exceed 16 KiB")
	}
	var cfg LinuxConfig
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return LinuxConfig{}, fmt.Errorf("decode updater settings: %w", err)
	}
	if dec.Decode(new(any)) != io.EOF {
		return LinuxConfig{}, errors.New("updater settings contain trailing data")
	}
	if err := cfg.validate(); err != nil {
		return LinuxConfig{}, err
	}
	cfg.settingsPath = path
	cfg.updaterProgram, err = os.Executable()
	if err != nil {
		return LinuxConfig{}, err
	}
	if err := requireRootPath(cfg.updaterProgram, false); err != nil {
		return LinuxConfig{}, fmt.Errorf("installed updater executable: %w", err)
	}
	return cfg, nil
}

func (c LinuxConfig) Paths() Paths {
	return Paths{
		StateDir: c.StateDir, CacheDir: c.CacheDir, Executable: c.Executable,
		Config: c.Config, DataDir: c.DataDir, EncryptionKey: c.EncryptionKey,
		MediaConfig: c.MediaConfig, TrialFile: c.TrialFile,
	}
}

func (c *LinuxConfig) validate() error {
	if !systemUnitName.MatchString(c.Unit) || strings.HasSuffix(c.Unit, "@.service") || c.AppUser == "" {
		return errors.New("a concrete systemd service unit and dedicated app user are required")
	}
	if c.RecoveryUnit == "" {
		c.RecoveryUnit = defaultRecoveryUnit
	}
	if !systemUnitName.MatchString(c.RecoveryUnit) || strings.HasSuffix(c.RecoveryUnit, "@.service") || c.RecoveryUnit == c.Unit {
		return errors.New("a separate concrete systemd recovery service unit is required")
	}
	account, err := user.Lookup(c.AppUser)
	if err != nil {
		return errors.New("the configured NVR service account does not exist")
	}
	uid, err := strconv.ParseUint(account.Uid, 10, 32)
	if err != nil || uid == 0 {
		return errors.New("the NVR service account must have a non-root UID")
	}
	gid, err := strconv.ParseUint(account.Gid, 10, 32)
	if err != nil || gid == 0 {
		return errors.New("the NVR service account must have a non-root primary group")
	}
	c.appUID, c.appGID = uint32(uid), uint32(gid)

	for _, p := range []string{c.StateDir, c.CacheDir, c.Executable, c.Config, c.DataDir, c.TrialFile, c.Socket, c.ProbeSocket} {
		if !cleanAbsolute(p) {
			return errors.New("updater paths must be clean absolute non-root paths")
		}
	}
	for _, optional := range []string{c.MediaConfig, c.EncryptionKey} {
		if optional != "" && !cleanAbsolute(optional) {
			return errors.New("optional media config and key paths must be clean and absolute")
		}
	}
	if c.Socket == c.ProbeSocket || len(c.Socket) > 103 || len(c.ProbeSocket) > 103 {
		return errors.New("control and probe sockets must have distinct paths of at most 103 bytes")
	}
	if c.TrialFile == c.Executable {
		return errors.New("the trial marker must use a separate path")
	}
	for _, dir := range []string{c.StateDir, filepath.Dir(c.Executable), filepath.Dir(c.TrialFile)} {
		if err := requireRootPath(dir, true); err != nil {
			return err
		}
	}
	if info, err := os.Lstat(c.Executable); err == nil {
		if !info.Mode().IsRegular() || !rootControlled(info) || info.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 {
			return errors.New("the installed NVR executable must be a root-owned regular file without set-ID bits")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, dir := range []string{c.CacheDir, c.DataDir, filepath.Dir(c.ProbeSocket), filepath.Dir(c.Socket)} {
		if err := requireRootPath(filepath.Dir(dir), true); err != nil {
			return err
		}
	}
	for _, path := range []string{c.Config, c.MediaConfig, c.EncryptionKey} {
		if path != "" && !pathContains(c.DataDir, path) {
			if err := requireRootPath(filepath.Dir(path), true); err != nil {
				return err
			}
		}
	}
	if pathContains(c.DataDir, c.TrialFile) || pathContains(c.CacheDir, c.TrialFile) ||
		pathContains(c.DataDir, c.Executable) || pathContains(c.CacheDir, c.Executable) {
		return errors.New("the executable and trial marker must be outside app-owned data and cache")
	}
	if c.ObservationSeconds == 0 {
		c.ObservationSeconds = 20
	}
	if c.ObservationSeconds < 5 || c.ObservationSeconds > 120 {
		return errors.New("observation_seconds must be between 5 and 120")
	}
	return nil
}

func cleanAbsolute(path string) bool {
	return canonicalPath(path) && !strings.ContainsAny(path, "\x00\r\n")
}

func rootControlled(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == 0 && info.Mode().Perm()&0022 == 0
}

// requireRootPath checks all ancestor directories so an unprivileged process
// cannot replace the validated pathname with a symlink before it is opened.
func requireRootPath(path string, directory bool) error {
	if path != "/" && !cleanAbsolute(path) {
		return errors.New("expected a clean absolute system path")
	}
	for {
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !rootControlled(info) || (directory && !info.IsDir()) || (!directory && !info.Mode().IsRegular()) {
			return fmt.Errorf("system path %q must be root-controlled and contain no symlinks", path)
		}
		if path == "/" {
			return nil
		}
		path, directory = filepath.Dir(path), true
	}
}

func (c LinuxConfig) observationWindow() time.Duration {
	return time.Duration(c.ObservationSeconds) * time.Second
}
