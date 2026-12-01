package ftp

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	ftpserverlib "github.com/fclairamb/ftpserverlib"
	"github.com/google/uuid"
	"github.com/spf13/afero"

	coreauth "github.com/lalmax-pro/lalmax-nvr/internal/auth"
	"github.com/lalmax-pro/lalmax-nvr/internal/model"
	"github.com/lalmax-pro/lalmax-nvr/internal/storage"
)

var logger = slog.Default().With("component", "ftp")

// Server implements an FTP server for camera file uploads using ftpserverlib.
// It satisfies the ftpserverlib.MainDriver interface for authentication and
// delegates file operations to clientDriver (afero.Fs + extensions).
type Server struct {
	addr         string
	portRange    string
	username     string
	password     string
	passwordHash string
	storageMgr   *storage.Manager
	db           storage.RecordingRepository
	life         lifecycle
}

// NewServer creates a new FTP server bound to addr with the given credentials.
// portRange should be in "start-end" format (e.g. "50000-50100") for passive transfers.
func NewServer(addr, portRange, username, password string, storageMgr *storage.Manager, db storage.RecordingRepository) *Server {
	return NewServerWithHash(addr, portRange, username, password, "", storageMgr, db)
}

// NewServerWithHash creates an FTP server that can authenticate using the
// configured NVR password hash. When passwordHash is present it takes
// precedence over password; password is retained for legacy configurations.
func NewServerWithHash(addr, portRange, username, password, passwordHash string, storageMgr *storage.Manager, db storage.RecordingRepository) *Server {
	return &Server{
		addr:         addr,
		portRange:    portRange,
		username:     username,
		password:     password,
		passwordHash: passwordHash,
		storageMgr:   storageMgr,
		db:           db,
	}
}

// ---- MainDriver interface (ftpserverlib) ----

// GetSettings returns the server configuration.
func (s *Server) GetSettings() (*ftpserverlib.Settings, error) {
	settings := &ftpserverlib.Settings{
		ListenAddr: s.addr,
		Banner:     "lalmax-nvr FTP Server",
	}

	if s.portRange != "" {
		parts := strings.Split(s.portRange, "-")
		if len(parts) == 2 {
			start, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
			end, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
			if err1 == nil && err2 == nil && start > 0 && end >= start {
				settings.PassiveTransferPortRange = &ftpserverlib.PortRange{Start: start, End: end}
			}
		}
	}

	return settings, nil
}

// ClientConnected returns the welcome message sent before authentication.
func (s *Server) ClientConnected(cc ftpserverlib.ClientContext) (string, error) {
	if err := s.available(); err != nil {
		return err.Error(), err
	}
	return "220 Welcome to lalmax-nvr FTP Server", nil
}

// ClientDisconnected is called when a client disconnects (even unauthenticated).
func (s *Server) ClientDisconnected(cc ftpserverlib.ClientContext) {}

// AuthUser validates credentials. Only the configured username/password are accepted;
// anonymous access is always rejected.
func (s *Server) AuthUser(cc ftpserverlib.ClientContext, user, pass string) (ftpserverlib.ClientDriver, error) {
	if err := s.available(); err != nil {
		return nil, err
	}
	if user == "" || pass == "" {
		return nil, fmt.Errorf("ftp: authentication requires username and password")
	}
	if user != s.username {
		return nil, fmt.Errorf("ftp: invalid credentials")
	}
	if s.passwordHash != "" {
		if !coreauth.CheckPassword(pass, s.passwordHash) {
			return nil, fmt.Errorf("ftp: invalid credentials")
		}
	} else if !coreauth.ConstantTimeEqual(pass, s.password) {
		return nil, fmt.Errorf("ftp: invalid credentials")
	}
	cc.SetPath("/")
	return &clientDriver{server: s}, nil
}

// GetTLSConfig rejects TLS upgrades because this server only supports plain FTP.
// ftpserverlib v0.30.0 checks the error but not a nil TLS config in AUTH.
func (s *Server) GetTLSConfig() (*tls.Config, error) {
	return nil, fmt.Errorf("FTPS is not supported by this server")
}

// ---- clientDriver: afero.Fs + extensions ----

// clientDriver implements ftpserverlib.ClientDriver (extends afero.Fs) plus the
// ClientDriverExtensionFileList and ClientDriverExtentionFileTransfer extensions
// for directory listing and file upload/download.
type clientDriver struct {
	server *Server
}

// resolvePath maps a virtual FTP path to a real filesystem path inside the
// storage root, rejecting any path traversal attempts.
func (d *clientDriver) resolvePath(name string) (string, error) {
	// FTP uses slash-separated virtual paths on every operating system.
	// Reject traversal before cleaning, so /../camera cannot be normalized away.
	virtual := strings.ReplaceAll(name, "\\", "/")
	for _, part := range strings.Split(virtual, "/") {
		if part == ".." {
			return "", fmt.Errorf("ftp: access denied: %s", name)
		}
	}
	clean := strings.TrimPrefix(path.Clean("/"+virtual), "/")
	rootAbs, err := filepath.Abs(d.server.storageMgr.RootDir())
	if err != nil {
		return "", fmt.Errorf("ftp: failed to resolve root: %w", err)
	}
	realPath := filepath.Join(rootAbs, filepath.FromSlash(clean))
	return storage.ValidatePath(rootAbs, realPath)
}

// ---- afero.Fs implementation ----

func (d *clientDriver) Name() string { return "lalmax-nvr" }

func (d *clientDriver) Create(name string) (afero.File, error) {
	return d.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o666)
}

func (d *clientDriver) Mkdir(name string, perm os.FileMode) error {
	return d.mutate(name, func(path string) error { return os.Mkdir(path, perm) })
}

func (d *clientDriver) MkdirAll(path string, perm os.FileMode) error {
	return d.mutate(path, func(path string) error { return os.MkdirAll(path, perm) })
}

func (d *clientDriver) Open(name string) (afero.File, error) {
	return d.OpenFile(name, os.O_RDONLY, 0)
}

func (d *clientDriver) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	var finished func(error)
	if flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC|os.O_APPEND) != 0 {
		if err := d.server.beginWrite(); err != nil {
			return nil, err
		}
		finished = d.server.endWrite
	}
	realPath, err := d.resolvePath(name)
	if err == nil {
		var f *os.File
		f, err = os.OpenFile(realPath, flag, perm)
		if err == nil {
			return &fileWrapper{File: f, finished: finished}, nil
		}
	}
	if finished != nil {
		finished(nil)
	}
	return nil, err
}

func (d *clientDriver) Remove(name string) error {
	return d.mutate(name, os.Remove)
}

func (d *clientDriver) Chown(name string, uid, gid int) error {
	return nil // not meaningful for this driver
}

func (d *clientDriver) RemoveAll(path string) error {
	return d.mutate(path, os.RemoveAll)
}

func (d *clientDriver) Rename(oldname, newname string) error {
	return d.mutate(oldname, func(realOld string) error {
		realNew, err := d.resolvePath(newname)
		if err != nil {
			return err
		}
		return os.Rename(realOld, realNew)
	})
}

func (d *clientDriver) Stat(name string) (os.FileInfo, error) {
	realPath, err := d.resolvePath(name)
	if err != nil {
		return nil, err
	}
	return os.Stat(realPath)
}

func (d *clientDriver) Chmod(name string, mode os.FileMode) error {
	return d.mutate(name, func(path string) error { return os.Chmod(path, mode) })
}

func (d *clientDriver) Chtimes(name string, atime time.Time, mtime time.Time) error {
	return d.mutate(name, func(path string) error { return os.Chtimes(path, atime, mtime) })
}

func (d *clientDriver) mutate(name string, do func(string) error) error {
	if err := d.server.beginWrite(); err != nil {
		return err
	}
	defer d.server.endWrite(nil)
	realPath, err := d.resolvePath(name)
	if err != nil {
		return err
	}
	return do(realPath)
}

// ---- ClientDriverExtensionFileList ----

// ReadDir lists directory contents, filtering out hidden files and .tmp artifacts.
func (d *clientDriver) ReadDir(name string) ([]os.FileInfo, error) {
	realPath, err := d.resolvePath(name)
	if err != nil {
		return nil, err
	}

	entries, err := os.ReadDir(realPath)
	if err != nil {
		return nil, err
	}

	infos := make([]os.FileInfo, 0, len(entries))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") || strings.HasSuffix(e.Name(), ".tmp") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		infos = append(infos, info)
	}
	return infos, nil
}

// ---- ClientDriverExtentionFileTransfer ----

// GetHandle handles file uploads and downloads.
//
// Upload (O_WRONLY|O_CREATE): requires path /camera_id/filename.
// The file is auto-named as {camera_id}_{timestamp_ms}.{ext} in the camera's
// storage directory. On close, a DB recording entry is created.
//
// Download (O_RDONLY): serves the file at the given path with optional seek offset.
func (d *clientDriver) GetHandle(name string, flags int, offset int64) (ftpserverlib.FileTransfer, error) {
	if flags == os.O_RDONLY {
		if err := d.server.available(); err != nil {
			return nil, err
		}
		return d.handleDownload(name, offset)
	}
	return d.handleUpload(name)
}

func (d *clientDriver) handleDownload(name string, offset int64) (ftpserverlib.FileTransfer, error) {
	realPath, err := d.resolvePath(name)
	if err != nil {
		return nil, err
	}

	f, err := os.Open(realPath)
	if err != nil {
		return nil, err
	}

	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			f.Close()
			return nil, err
		}
	}

	return f, nil
}

func (d *clientDriver) handleUpload(name string) (transfer ftpserverlib.FileTransfer, err error) {
	virtual := strings.ReplaceAll(name, "\\", "/")
	for _, part := range strings.Split(virtual, "/") {
		if part == ".." {
			return nil, fmt.Errorf("ftp: invalid upload path %q", name)
		}
	}
	cleanPath := strings.TrimPrefix(path.Clean("/"+virtual), "/")
	parts := strings.Split(cleanPath, "/")

	if len(parts) != 2 || parts[0] == "" || parts[1] == "" || parts[0] == "." {
		return nil, fmt.Errorf("ftp: invalid upload path %q, expected /camera_id/filename", name)
	}

	cameraID := parts[0]
	ext := filepath.Ext(parts[len(parts)-1])
	if ext == "" {
		ext = ".dat"
	}

	if err := d.server.beginWrite(); err != nil {
		return nil, err
	}
	defer func() {
		if transfer == nil {
			d.server.endWrite(nil)
		}
	}()
	if err := d.server.storageMgr.EnsureCameraDir(cameraID); err != nil {
		return nil, fmt.Errorf("ftp: cannot create camera directory: %w", err)
	}

	timestamp := time.Now().UnixMilli()
	autoName := fmt.Sprintf("%s_%d%s", cameraID, timestamp, ext)
	finalPath := filepath.Join(d.server.storageMgr.RootDir(), cameraID, autoName)

	f, err := os.Create(finalPath)
	if err != nil {
		return nil, fmt.Errorf("ftp: cannot create file: %w", err)
	}

	return &uploadFileTransfer{
		File:      f,
		server:    d.server,
		cameraID:  cameraID,
		filePath:  finalPath,
		format:    extToFormat(ext),
		startedAt: time.Now(),
	}, nil
}

// ---- file wrappers ----

// fileWrapper adapts *os.File to satisfy afero.File (adds WriteString).
type fileWrapper struct {
	*os.File
	finished func(error)
	once     sync.Once
}

func (f *fileWrapper) WriteString(s string) (int, error) {
	return f.File.WriteString(s)
}

func (f *fileWrapper) Close() error {
	err := f.File.Close()
	if f.finished != nil {
		f.once.Do(func() { f.finished(err) })
	}
	return err
}

// uploadFileTransfer persists the file and its index entry before releasing
// its write admission.
type uploadFileTransfer struct {
	*os.File
	server      *Server
	cameraID    string
	filePath    string
	format      model.Format
	startedAt   time.Time
	transferErr error
	closeOnce   sync.Once
	closeErr    error
}

func (u *uploadFileTransfer) Close() error {
	u.closeOnce.Do(func() {
		u.closeErr = u.finalize()
		u.server.endWrite(u.closeErr)
	})
	return u.closeErr
}

// TransferError is called by the FTP library when a transfer is interrupted.
// Retain the bytes for operator recovery and do not index an incomplete upload.
func (u *uploadFileTransfer) TransferError(err error) {
	u.transferErr = err
}

func (u *uploadFileTransfer) finalize() error {
	info, statErr := u.File.Stat()
	syncErr := u.File.Sync()
	if err := errors.Join(u.transferErr, statErr, syncErr, u.File.Close()); err != nil {
		return err
	}

	endedAt := time.Now()
	recording := &model.Recording{
		ID:        uuid.New().String(),
		CameraID:  u.cameraID,
		FilePath:  u.filePath,
		Format:    u.format,
		StartedAt: u.startedAt,
		EndedAt:   endedAt,
		Duration:  endedAt.Sub(u.startedAt).Seconds(),
		FileSize:  info.Size(),
		Merged:    false,
	}

	if u.server.db != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := u.server.db.InsertRecording(ctx, recording); err != nil {
			logger.Error("failed to insert recording for uploaded file", "file_path", u.filePath, "error", err)
			return fmt.Errorf("index uploaded file: %w", err)
		}
	}

	return nil
}

// extToFormat maps a file extension to a model.Format.
func extToFormat(ext string) model.Format {
	switch strings.ToLower(strings.TrimPrefix(ext, ".")) {
	case "mp4", "h264", "avi", "mkv", "mov":
		return model.FormatH264
	case "jpg", "jpeg":
		return model.FormatMJPEG
	default:
		return model.Format("unknown")
	}
}
