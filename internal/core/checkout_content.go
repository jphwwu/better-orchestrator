package core

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Hash the raw checkout bytes, including executable modes and symlink targets.
// Applying Git clean filters here could hide differences between tested files.
func checkoutContentTree(ctx context.Context, root *os.Root, objectIDLength int, status, index []string, gitlinks map[string]string) (string, error) {
	newHash := sha1.New
	if objectIDLength == sha256.Size*2 {
		newHash = sha256.New
	}

	tree := checkoutPath{}
	for _, entry := range index {
		meta, path, ok := strings.Cut(entry, "\t")
		if !ok || !strings.HasPrefix(meta, "H ") || !strings.HasSuffix(meta, " 0") {
			return "", errors.New("cannot verify a checkout with unchecked or unmerged entries")
		}
		node := tree.add(path)
		if strings.HasPrefix(meta, "H 160000 ") {
			if gitlinks[path] == "" {
				return "", fmt.Errorf("cannot represent submodule %q by its commit", path)
			}
			node.gitlink = gitlinks[path]
		}
	}
	for _, entry := range status {
		if path, ok := strings.CutPrefix(entry, "? "); ok {
			tree.add(path)
		}
	}

	id, err := tree.objectID(ctx, root, ".", newHash)
	return hex.EncodeToString(id), err
}

type checkoutPath struct {
	listed   bool
	gitlink  string
	children map[string]*checkoutPath
}

func (p *checkoutPath) add(path string) *checkoutPath {
	for name := range strings.SplitSeq(path, "/") {
		if p.children == nil {
			p.children = make(map[string]*checkoutPath)
		}
		if p.children[name] == nil {
			p.children[name] = &checkoutPath{}
		}
		p = p.children[name]
	}
	p.listed = true
	return p
}

type contentEntry struct {
	mode string
	id   []byte
}

func (p *checkoutPath) objectID(ctx context.Context, root *os.Root, dir string, newHash func() hash.Hash) ([]byte, error) {
	entries := make(map[string]contentEntry, len(p.children))
	for name, child := range p.children {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		path := filepath.Join(dir, name)
		if child.gitlink != "" {
			id, err := hex.DecodeString(child.gitlink)
			if err != nil {
				return nil, err
			}
			entries[name] = contentEntry{mode: "160000", id: id}
			continue
		}
		info, err := root.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}

		if info.IsDir() {
			id, err := child.objectID(ctx, root, path, newHash)
			if err != nil {
				return nil, err
			}
			if id != nil {
				// Git sorts directory names as if they end in a slash.
				entries[name+"/"] = contentEntry{mode: "40000", id: id}
			}
		} else if child.listed {
			entry, err := checkoutBlob(ctx, root, path, info, newHash)
			if err != nil {
				return nil, err
			}
			entries[name] = entry
		}
	}
	if len(entries) == 0 && dir != "." {
		return nil, nil
	}

	var contents bytes.Buffer
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		entry := entries[name]
		fmt.Fprintf(&contents, "%s %s\x00", entry.mode, strings.TrimSuffix(name, "/"))
		contents.Write(entry.id)
	}

	digest := newHash()
	fmt.Fprintf(digest, "tree %d\x00", contents.Len())
	digest.Write(contents.Bytes())
	return digest.Sum(nil), nil
}

func checkoutBlob(ctx context.Context, root *os.Root, path string, info os.FileInfo, newHash func() hash.Hash) (contentEntry, error) {
	digest := newHash()
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := root.Readlink(path)
		if err != nil {
			return contentEntry{}, err
		}
		fmt.Fprintf(digest, "blob %d\x00%s", len(target), target)
		return contentEntry{mode: "120000", id: digest.Sum(nil)}, nil
	}
	if !info.Mode().IsRegular() {
		return contentEntry{}, fmt.Errorf("cannot hash non-regular file %q", path)
	}

	file, err := openRevisionFile(root, path, info)
	if err != nil {
		return contentEntry{}, err
	}
	defer file.Close()

	fmt.Fprintf(digest, "blob %d\x00", info.Size())
	n, err := io.Copy(digest, revisionReader{ctx, file})
	if err != nil {
		return contentEntry{}, err
	}
	if n != info.Size() {
		return contentEntry{}, fmt.Errorf("file changed while hashing %q", path)
	}
	mode := "100644"
	if info.Mode()&0100 != 0 {
		mode = "100755"
	}
	return contentEntry{mode: mode, id: digest.Sum(nil)}, nil
}
