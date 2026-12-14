package publisher

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"syscall"
	"time"
)

// Only validated public payloads and allowlisted JSON pass through this
// directory. Downloads and XPI validation use the sync-only /tmp mount.
const stagingDir = ".publishing"
const lockPath = ".writer"

type Store struct {
	root    *os.Root
	lock    *os.File
	index   inventoryIndex
	active  map[string]record
	retired map[string]time.Time
}

// Open holds the sole writer lock for the lifetime of the daemon.
func Open(ctx context.Context, directory string) (*Store, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return nil, errors.New("could not create runtime directory")
	}
	info, err := os.Lstat(directory)
	if err != nil || !info.IsDir() {
		return nil, errors.New("runtime directory must be a real directory")
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, errors.New("could not open runtime directory")
	}
	store, err := openStore(ctx, root)
	if err != nil {
		_ = root.Close()
	}
	return store, err
}

func openStore(ctx context.Context, root *os.Root) (*Store, error) {
	layout := []struct {
		path string
		mode fs.FileMode
	}{
		{stagingDir, 0o700},
		{"public", 0o755}, {"public/extensions", 0o755},
		{"public/assets", 0o755}, {"public/assets/icons", 0o755},
	}
	for _, directory := range layout {
		err := root.Mkdir(directory.path, directory.mode)
		if err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, fmt.Errorf("could not create %s directory", directory.path)
		}
		if err == nil && directory.mode == 0o755 {
			// The Nginx worker may use a different UID and the caller may use
			// a restrictive umask. Never change permissions on existing paths.
			if err := root.Chmod(directory.path, directory.mode); err != nil {
				return nil, fmt.Errorf("could not prepare %s for read-only serving", directory.path)
			}
		}
		info, err := root.Lstat(directory.path)
		if err != nil || !info.IsDir() || (directory.mode == 0o700 && info.Mode().Perm()&0o077 != 0) {
			return nil, fmt.Errorf("unsafe %s directory", directory.path)
		}
	}
	lock, err := root.OpenFile(lockPath, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, errors.New("could not open the publication lock")
	}
	info, err := lock.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		_ = lock.Close()
		return nil, errors.New("publication lock must be a private regular file")
	}
	if err := lockStore(ctx, lock); err != nil {
		_ = lock.Close()
		return nil, err
	}
	return &Store{
		root: root, lock: lock,
		index: inventoryIndex{
			owners: make(map[string]owner),
			latest: make(map[string]record),
			gecko:  make(map[string]owner),
		},
		active:  make(map[string]record),
		retired: make(map[string]time.Time),
	}, nil
}

func lockStore(ctx context.Context, file *os.File) error {
	wait := time.NewTicker(25 * time.Millisecond)
	defer wait.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			return errors.New("could not lock extension storage")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-wait.C:
		}
	}
}

func (s *Store) Close() error {
	if s.root == nil {
		return nil
	}
	err := errors.Join(s.lock.Close(), s.root.Close())
	s.root = nil
	return err
}

func (s *Store) stage(contents io.Reader, mode fs.FileMode) (string, error) {
	temp := stagingDir + "/tmp-" + rand.Text()
	file, err := s.root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", errors.New("could not create private staging file")
	}
	_, copyErr := io.Copy(file, contents)
	var prepareErr error
	if copyErr == nil {
		prepareErr = file.Chmod(mode)
		if prepareErr == nil {
			prepareErr = file.Sync()
		}
	}
	closeErr := file.Close()
	if err := errors.Join(copyErr, prepareErr, closeErr); err != nil {
		_ = s.root.Remove(temp)
		return "", err
	}
	return temp, nil
}

// linkBlob installs a completed file without replacing anything at its name.
func (s *Store) linkBlob(ctx context.Context, staging, destination string, size int64, sha string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	err := s.root.Link(staging, destination)
	if err == nil {
		return nil
	}
	if !errors.Is(err, fs.ErrExist) {
		return errors.New("could not publish immutable file")
	}
	return s.verifyBlob(ctx, destination, size, sha)
}

func (s *Store) verifyBlob(ctx context.Context, file string, size int64, sha string) error {
	info, err := s.root.Lstat(file)
	if err != nil || !info.Mode().IsRegular() || info.Size() != size {
		return errors.New("existing published file differs from validated contents")
	}
	input, err := s.root.OpenFile(file, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return errors.New("could not verify existing published file")
	}
	defer input.Close()
	hash := sha256.New()
	count, err := io.Copy(hash, io.LimitReader(contextReader{ctx, input}, size+1))
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil || count != size || fmt.Sprintf("%x", hash.Sum(nil)) != sha {
		return errors.New("existing published file differs from validated contents")
	}
	return nil
}

func (s *Store) replace(staging, destination string) error {
	info, err := s.root.Lstat(destination)
	switch {
	case err == nil && info.Mode().IsRegular(), errors.Is(err, fs.ErrNotExist):
	default:
		return errors.New("publication destination is not a regular file")
	}
	return s.root.Rename(staging, destination)
}

type contextReader struct {
	ctx context.Context
	io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

// Reset switches readers to an empty catalogue before unlinking old blobs.
// Never recurse or remove arbitrary files, even in the disposable volume.
func (s *Store) Reset(ctx context.Context) error {
	if err := s.commit(ctx, make(map[string]record)); err != nil {
		return err
	}
	clear(s.retired)
	return s.Cleanup(time.Now())
}

const gracePeriod = 2 * time.Minute

var generated = map[string]*regexp.Regexp{
	stagingDir:            regexp.MustCompile(`^tmp-[A-Z2-7]{26}$`),
	"public/extensions":   regexp.MustCompile(`^[a-f0-9]{64}\.xpi$`),
	"public/assets/icons": regexp.MustCompile(`^[a-f0-9]{64}\.png$`),
}

// Cleanup runs between source passes. Open Linux file descriptors remain
// readable after unlink. Give clients with the prior JSON time to start a GET.
func (s *Store) Cleanup(now time.Time) error {
	live := make(map[string]bool)
	for _, rec := range s.active {
		live[publicPath(rec.PackagePath)] = true
		if rec.IconPath != "" {
			live[publicPath(rec.IconPath)] = true
		}
	}
	for dir, pattern := range generated {
		entries, err := fs.ReadDir(s.root.FS(), dir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if !entry.Type().IsRegular() || !pattern.MatchString(entry.Name()) {
				continue
			}
			file := path.Join(dir, entry.Name())
			if live[file] {
				delete(s.retired, file)
				continue
			}
			if now.Before(s.retired[file]) {
				continue
			}
			if err := s.root.Remove(file); err != nil {
				return err
			}
			delete(s.retired, file)
		}
	}
	return nil
}
