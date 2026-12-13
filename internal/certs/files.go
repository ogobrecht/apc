package certs

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/ogobrecht/apc/internal/safepath"
)

const maxPEM = 64 << 10

type stamp struct {
	ID      string   `json:"id"`
	Digest  [32]byte `json:"sha256"`
	Private bool     `json:"private,omitempty"`
}

type fileContent struct {
	stamp
	pem []byte
}

func inspect(ctx context.Context, dir *os.Root, name string, key bool) (*fileContent, error) {
	before, err := safepath.ExactEntry(dir, name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, fmt.Errorf("unsafe output %q: expected a regular file", name)
	}
	file, err := dir.OpenFile(name, os.O_RDONLY|safepath.Nonblock, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || !os.SameFile(info, before) {
		return nil, fmt.Errorf("output %q changed while opening", name)
	}
	id, links, err := safepath.Identify(file, info)
	if err != nil {
		return nil, err
	}
	if links != 1 {
		return nil, fmt.Errorf("unsafe output %q: expected exactly one link", name)
	}
	content := &fileContent{stamp: stamp{ID: id}}
	if key {
		content.Private, err = keyIsPrivate(file, info)
		if err != nil {
			return nil, err
		}
	}
	hash := sha256.New()
	reader := contextReader{ctx, file}
	data, err := io.ReadAll(io.LimitReader(reader, maxPEM+1))
	if err != nil {
		return nil, err
	}
	hash.Write(data)
	if len(data) <= maxPEM {
		content.pem = data
	} else if _, err := io.Copy(hash, reader); err != nil {
		return nil, err
	}
	copy(content.Digest[:], hash.Sum(nil))
	current, err := safepath.ExactEntry(dir, name)
	if err != nil {
		return nil, err
	}
	_, links, err = safepath.Identify(file, current)
	if err != nil {
		return nil, err
	}
	if links != 1 || !os.SameFile(info, current) || info.Size() != current.Size() ||
		!info.ModTime().Equal(current.ModTime()) || info.Mode() != current.Mode() {
		return nil, fmt.Errorf("output %q changed while reading", name)
	}
	return content, nil
}

type contextReader struct {
	context.Context
	io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

func matches(current *fileContent, expected *stamp) bool {
	if current == nil || expected == nil {
		return current == nil && expected == nil
	}
	return current.stamp == *expected
}

type observed struct {
	parent string
	file   *fileContent
}

func observe(ctx context.Context, path string, key bool) (observed, error) {
	dir, err := safepath.OpenParent(path, false)
	if errors.Is(err, os.ErrNotExist) {
		return observed{}, nil
	}
	if err != nil {
		return observed{}, err
	}
	defer dir.Close()
	parent, err := safepath.ParentIdentity(dir)
	if err != nil {
		return observed{}, err
	}
	file, err := inspect(ctx, dir, filepath.Base(path), key)
	if err != nil {
		return observed{}, err
	}
	return observed{parent, file}, safepath.VerifyParent(path, dir)
}

func stage(dir *os.Root, name string, data []byte, key bool) error {
	mode := os.FileMode(0o644)
	if key {
		mode = 0o600
	}
	file, err := dir.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	defer file.Close()
	if key {
		if err := protectKey(file); err != nil {
			return err
		}
	}
	if _, err := file.Write(data); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	return file.Close()
}
