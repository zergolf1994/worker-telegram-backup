package backup

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Local mirrors the two channels on disk for an offline trial.
type Local struct{ Root string }

func writeAtomic(path string, r io.Reader, size int64) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".writing-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = io.CopyN(tmp, r, size)
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func (Local) SharedChannel() bool { return false }

func (l Local) DocumentSizes(ctx context.Context, channel string, refs []DocumentRef) ([]int64, error) {
	sizes := make([]int64, len(refs))
	for i, ref := range refs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		info, err := os.Stat(filepath.Join(l.Root, channel, ref.Key))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			sizes[i] = -1
		case err != nil:
			return nil, err
		case !info.Mode().IsRegular():
			sizes[i] = -1
		default:
			sizes[i] = info.Size()
		}
	}
	return sizes, nil
}

func (l Local) Put(ctx context.Context, channel, key, name string, size int64, data io.Reader) (Receipt, error) {
	if err := ctx.Err(); err != nil {
		return Receipt{}, err
	}
	dir := filepath.Join(l.Root, channel)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return Receipt{}, err
	}
	// File names are the local IDs. A positive message ID indicates a committed write.
	return Receipt{MessageID: 1}, writeAtomic(filepath.Join(dir, key), data, size)
}

func (l Local) Get(ctx context.Context, channel, key string, id int64, dst io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	src, err := os.Open(filepath.Join(l.Root, channel, key))
	if err != nil {
		return err
	}
	defer src.Close()
	_, err = io.Copy(dst, src)
	return err
}

func (l Local) Delete(ctx context.Context, channel, key string, id int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	err := os.Remove(filepath.Join(l.Root, channel, key))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func (l Local) Manifests(ctx context.Context, visit func(string, string, int64) error) error {
	for _, channel := range []string{"source", "processed"} {
		entries, err := os.ReadDir(filepath.Join(l.Root, channel))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if strings.HasSuffix(entry.Name(), ".json") {
				if err := visit(channel, entry.Name(), 1); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
