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
	"syscall"
)

// Hash the raw checkout bytes, including executable modes and symlink targets.
// Applying Git clean filters here could hide differences between tested files.
func checkoutContentTree(ctx context.Context, root *os.Root, objectIDLength int, status, index []string, gitlinks map[string]checkoutGitlink) (treeID, problem string) {
	newHash := sha1.New
	if objectIDLength == sha256.Size*2 {
		newHash = sha256.New
	}

	tree := checkoutPath{}
	for _, entry := range index {
		meta, path, ok := strings.Cut(entry, "\t")
		if !ok || !strings.HasPrefix(meta, "H ") || !strings.HasSuffix(meta, " 0") {
			return "", "cannot verify a checkout with unchecked or unmerged index entries"
		}
		node := tree.add(path)
		if strings.HasPrefix(meta, "H 160000 ") {
			link := gitlinks[path]
			if link.problem != "" {
				return "", link.problem
			}
			if link.commit == "" {
				return "", "cannot represent a submodule by its commit"
			}
			node.gitlink = link.commit
		}
	}
	for _, entry := range status {
		if path, ok := strings.CutPrefix(entry, "? "); ok {
			tree.add(path)
		}
	}

	id, problem := tree.objectID(ctx, root, ".", newHash)
	return hex.EncodeToString(id), problem
}

// These messages are persisted and sent to coordinators. Keep raw errors
// (including filesystem paths and any credentials in names) out of them.
func treeReadProblem(operation string, err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "checkout tree calculation timed out"
	case errors.Is(err, context.Canceled):
		return "checkout tree calculation was canceled"
	case errors.Is(err, os.ErrPermission):
		return operation + ": permission denied"
	case errors.Is(err, os.ErrNotExist):
		return operation + ": entry disappeared"
	default:
		return operation
	}
}

type checkoutPath struct {
	listed    bool
	exactName bool
	gitlink   string
	children  map[string]*checkoutPath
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

// Looking up a Git path can succeed for a different spelling. Check the
// directory entries byte for byte, including the parents of files and gitlinks.
// Only remember names already in the tree. Never descend into ignored entries.
func (p *checkoutPath) markExactNames(ctx context.Context, root *os.Root, dir string) error {
	remaining := len(p.children)
	if remaining == 0 {
		return nil
	}
	d, err := root.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer d.Close()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		names, err := d.Readdirnames(256)
		for _, name := range names {
			if child := p.children[name]; child != nil && !child.exactName {
				child.exactName = true
				remaining--
			}
		}
		if err != nil && err != io.EOF {
			return err
		}
		if remaining == 0 || err == io.EOF {
			return nil
		}
	}
}

type contentEntry struct {
	mode string
	id   []byte
}

func (p *checkoutPath) objectID(ctx context.Context, root *os.Root, dir string, newHash func() hash.Hash) ([]byte, string) {
	if err := p.markExactNames(ctx, root, dir); err != nil {
		return nil, treeReadProblem("cannot verify checkout path names", err)
	}
	entries := make(map[string]contentEntry, len(p.children))
	for name, child := range p.children {
		if err := ctx.Err(); err != nil {
			return nil, treeReadProblem("cannot hash checkout tree", err)
		}
		path := filepath.Join(dir, name)
		info, err := root.Lstat(path)
		if errors.Is(err, os.ErrNotExist) && !child.exactName && child.gitlink == "" {
			continue // A tracked path deleted from the checkout.
		}
		if err != nil {
			return nil, treeReadProblem("cannot inspect checkout entry", err)
		}
		if !child.exactName {
			return nil, "checkout path spelling differs from Git"
		}
		if child.gitlink != "" {
			if !info.IsDir() {
				return nil, "submodule directory changed while hashing"
			}
			id, err := hex.DecodeString(child.gitlink)
			if err != nil {
				return nil, "invalid submodule commit ID"
			}
			entries[name] = contentEntry{mode: "160000", id: id}
			continue
		}
		if info.IsDir() {
			id, problem := child.objectID(ctx, root, path, newHash)
			if problem != "" {
				return nil, problem
			}
			if id != nil {
				// Git sorts directory names as if they end in a slash.
				entries[name+"/"] = contentEntry{mode: "40000", id: id}
			}
		} else if child.listed {
			entry, problem := checkoutBlob(ctx, root, path, info, newHash)
			if problem != "" {
				return nil, problem
			}
			entries[name] = entry
		}
	}
	if len(entries) == 0 && dir != "." {
		return nil, ""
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
	return digest.Sum(nil), ""
}

func checkoutBlob(ctx context.Context, root *os.Root, path string, info os.FileInfo, newHash func() hash.Hash) (contentEntry, string) {
	digest := newHash()
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := root.Readlink(path)
		if err != nil {
			return contentEntry{}, treeReadProblem("cannot read checkout symlink", err)
		}
		fmt.Fprintf(digest, "blob %d\x00%s", len(target), target)
		return contentEntry{mode: "120000", id: digest.Sum(nil)}, ""
	}
	if !info.Mode().IsRegular() {
		return contentEntry{}, "cannot hash a non-regular file"
	}

	file, err := openRevisionFile(root, path, info)
	if err != nil {
		return contentEntry{}, treeReadProblem("cannot open checkout file", err)
	}
	defer file.Close()

	fmt.Fprintf(digest, "blob %d\x00", info.Size())
	n, err := io.Copy(digest, revisionReader{ctx, file})
	if err != nil {
		return contentEntry{}, treeReadProblem("cannot hash checkout file", err)
	}
	if n != info.Size() {
		return contentEntry{}, "file changed while hashing"
	}
	mode := "100644"
	if info.Mode()&0100 != 0 {
		mode = "100755"
	}
	return contentEntry{mode: mode, id: digest.Sum(nil)}, ""
}
