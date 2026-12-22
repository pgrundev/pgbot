package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// readRegular reads a file somebody handed over: a regular file, not a link or a
// device, and no larger than limit. "-" reads in.
func readRegular(path string, in io.Reader, limit int64) ([]byte, error) {
	name := path
	if path == "-" {
		name = "standard input"
	} else {
		before, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if !before.Mode().IsRegular() {
			return nil, fmt.Errorf("%s is not a regular file", path)
		}
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close() //nolint:errcheck // opened for reading
		if after, err := f.Stat(); err != nil || !os.SameFile(before, after) {
			return nil, fmt.Errorf("%s changed while it was being opened", path)
		}
		in = f
	}
	raw, err := io.ReadAll(io.LimitReader(in, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", name, limit)
	}
	return raw, nil
}

// writeRegular replaces path in one step, or creates it. It never writes through
// a link, and without overwrite it never replaces anything.
func writeRegular(path string, data []byte, overwrite bool) error {
	switch st, err := os.Lstat(path); {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	case !st.Mode().IsRegular():
		return fmt.Errorf("%s is not a regular file", path)
	case !overwrite:
		return fmt.Errorf("%s already exists", path)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".pgbot-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) //nolint:errcheck // gone after the rename
	_, err = tmp.Write(data)
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// emit writes a document to --out, or to w when it is empty.
func emit(w io.Writer, out string, data []byte) error {
	if out == "" {
		_, err := w.Write(data)
		return err
	}
	return writeRegular(out, data, false)
}
