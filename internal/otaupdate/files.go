package otaupdate

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const privateFile = 0600

type ownership struct {
	UID  int         `json:"uid"`
	GID  int         `json:"gid"`
	Mode os.FileMode `json:"mode"`
}

func atomicWrite(path string, mode os.FileMode, write func(io.Writer) error) error {
	return atomicWriteOwned(path, ownership{UID: -1, GID: -1, Mode: mode}, write)
}

func atomicWriteOwned(path string, owner ownership, write func(io.Writer) error) error {
	dir := filepath.Dir(path)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	return atomicWriteAt(root, filepath.Base(path), owner, write, nil)
}

func atomicWriteAt(root *os.Root, name string, owner ownership, write func(io.Writer) error, beforeRename func() error) error {
	tmp := ".nvr-ota-" + rand.Text()
	f, err := root.OpenFile(tmp, os.O_RDWR|os.O_CREATE|os.O_EXCL, privateFile)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	defer f.Close()
	if err := write(f); err != nil {
		return err
	}
	if owner.UID >= 0 || owner.GID >= 0 {
		if err := f.Chown(owner.UID, owner.GID); err != nil {
			return err
		}
	}
	if err := f.Chmod(owner.Mode.Perm()); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if beforeRename != nil {
		if err := beforeRename(); err != nil {
			return err
		}
	}
	if err := root.Rename(tmp, name); err != nil {
		return err
	}
	return syncRoot(root)
}

func syncDirectory(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func makeDirectory(path string) error {
	if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if err := checkDirectory(path, true); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(path))
}

func checkDirectory(path string, private bool) error {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return fmt.Errorf("use an existing canonical OTA directory: %s", path)
	}
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("not a directory: %s", path)
	}
	if private {
		owner, _, _, err := statMetadata(info)
		if err != nil || info.Mode().Perm() != 0700 || owner.UID != os.Geteuid() {
			return fmt.Errorf("updater state directory must be owned by the updater with mode 0700: %s", path)
		}
	}
	return nil
}

func validatePrivateStateFile(f *os.File) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	owner, _, _, err := statMetadata(info)
	if err != nil || info.Mode().Perm() != privateFile || owner.UID != os.Geteuid() {
		return errors.New("updater state file permissions or owner mismatch")
	}
	return nil
}

func canonicalPath(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && path != string(filepath.Separator)
}

func pathContains(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func unlinkDurable(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDirectory(filepath.Dir(path))
}

func syncRoot(root *os.Root) error {
	f, err := root.Open(".")
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func unlinkAt(root *os.Root, name string) error {
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		// A previous attempt may have removed it before syncing the directory.
		return syncRoot(root)
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
		return errors.New("unexpected file type at update data path")
	}
	if err := root.Remove(name); err != nil {
		return err
	}
	return syncRoot(root)
}

func freshFile(ctx context.Context, f *os.File, path string, before os.FileInfo) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	after, err := f.Stat()
	if err != nil {
		return err
	}
	current, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) || !os.SameFile(before, current) {
		return errors.New("file changed during update")
	}
	return nil
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

func copyFile(ctx context.Context, src string, maxBytes int64, expected string, output func(func(io.Writer) error) error) (string, error) {
	f, err := openRegular(src)
	if err != nil {
		return "", err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return "", err
	}
	if before.Size() > maxBytes {
		return "", errors.New("file exceeds update limit")
	}
	digest := sha256.New()
	write := func(w io.Writer) error {
		r := contextReader{ctx, io.LimitReader(f, maxBytes+1)}
		n, err := io.Copy(io.MultiWriter(w, digest), r)
		if err != nil {
			return err
		}
		if n > maxBytes || n != before.Size() {
			return errors.New("file size changed during update")
		}
		if expected != "" && hex.EncodeToString(digest.Sum(nil)) != expected {
			return errors.New("file checksum mismatch")
		}
		return freshFile(ctx, f, src, before)
	}
	if output == nil {
		err = write(io.Discard)
	} else {
		err = output(write)
	}
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func copyChecked(ctx context.Context, src, dest string, maxBytes int64, expected string, owner ownership) (string, error) {
	var output func(func(io.Writer) error) error
	if dest != "" {
		output = func(write func(io.Writer) error) error { return atomicWriteOwned(dest, owner, write) }
	}
	return copyFile(ctx, src, maxBytes, expected, output)
}

func readSmallFile(path string, maxBytes int64) ([]byte, error) {
	f, err := openRegular(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, errors.New("file exceeds update limit")
	}
	return data, nil
}
