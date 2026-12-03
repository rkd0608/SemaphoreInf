package buildsource

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
)

// VerifyRetained checks the actual execution tree, including otherwise ignored files.
// Applying ignore rules again could conceal an added file from verification while
// allowing a build instruction to consume it.
func VerifyRetained(ctx context.Context, directory string, manifest Manifest) error {
	if err := manifest.Validate(); err != nil {
		return err
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	files := make(map[string]File, len(manifest.Files))
	directories := map[string]bool{".": true}
	for _, file := range manifest.Files {
		files[file.Path] = file
		for parent := path.Dir(file.Path); parent != "."; parent = path.Dir(parent) {
			directories[parent] = true
		}
	}
	seen := 0
	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			if !directories[name] {
				return errors.New("retained source contains an extra directory")
			}
			return nil
		}
		expected, ok := files[name]
		if !ok || !entry.Type().IsRegular() {
			return errors.New("retained source contains an extra file or link")
		}
		parent, err := openSourceParent(root, name)
		if err != nil {
			return err
		}
		defer func() { _ = parent.Close() }()
		input, err := openRegular(parent, path.Base(name))
		if err != nil {
			return err
		}
		defer func() { _ = input.Close() }()
		before, err := input.Stat()
		if err != nil {
			return err
		}
		hash := sha256.New()
		n, err := io.Copy(hash, io.LimitReader(contextReader{ctx, input}, expected.Size+1))
		if err != nil {
			return err
		}
		after, err := input.Stat()
		if err != nil {
			return err
		}
		if n != expected.Size || before.Size() != expected.Size || after.Size() != expected.Size ||
			!before.ModTime().Equal(after.ModTime()) || before.Mode() != after.Mode() ||
			(before.Mode()&0o111 != 0) != expected.Executable ||
			fmt.Sprintf("sha256:%x", hash.Sum(nil)) != expected.SHA256 {
			return errors.New("retained source bytes or metadata differ")
		}
		seen++
		return nil
	})
	if err == nil && seen != len(files) {
		return errors.New("retained source is missing files")
	}
	return err
}
