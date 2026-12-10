// Package buildsource captures and verifies the bounded remote build context in ADR-124.
package buildsource

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	PolicyVersion   = 2
	MaxFiles        = 10000
	MaxFileBytes    = 64 << 20
	MaxTotalBytes   = 256 << 20
	MaxArchiveBytes = 272 << 20
)

type File struct {
	Path       string `json:"path"`
	Size       int64  `json:"size"`
	SHA256     string `json:"sha256"`
	Executable bool   `json:"executable"`
}

type Manifest struct {
	PolicyVersion int    `json:"policy_version"`
	Dockerfile    string `json:"dockerfile"`
	Files         []File `json:"files"`
}

func validPath(name string) bool {
	if name == "" || len(name) > 4096 || !utf8.ValidString(name) || strings.ContainsAny(name, "\\:") ||
		strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return false
	}
	parts := strings.Split(name, "/")
	if len(parts) > 64 {
		return false
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func excluded(name string) bool {
	parts := strings.Split(strings.ToLower(name), "/")
	for i, part := range parts {
		switch part {
		case ".git", ".hg", ".svn", ".aws", ".ssh", ".docker", ".kube", ".agent-harness", ".codex", ".claude", ".sema", "weights":
			return true
		}
		if part == ".env" || strings.HasPrefix(part, ".env.") ||
			(i > 0 && parts[i-1] == ".config" && part == "gcloud") {
			return true
		}
	}
	switch path.Ext(parts[len(parts)-1]) {
	case ".safetensors", ".gguf", ".ggml", ".pt", ".pth", ".ckpt", ".onnx", ".bin":
		return true
	}
	return false
}

func folded(name string) string {
	return strings.Map(func(r rune) rune {
		minimum := r
		for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
			if next < minimum {
				minimum = next
			}
		}
		return minimum
	}, name)
}

// Validate checks canonical order, path conflicts, policy and declared byte bounds.
func (m Manifest) Validate() error {
	if m.PolicyVersion != PolicyVersion || !validPath(m.Dockerfile) || excluded(m.Dockerfile) ||
		len(m.Files) == 0 || len(m.Files) > MaxFiles {
		return errors.New("invalid source manifest policy, Dockerfile or file count")
	}
	names := make(map[string]string)
	directories := make(map[string]bool)
	var total int64
	previous := ""
	found := false
	for _, file := range m.Files {
		hash, err := hex.DecodeString(strings.TrimPrefix(file.SHA256, "sha256:"))
		if !validPath(file.Path) || excluded(file.Path) || file.Path <= previous ||
			file.Size < 0 || file.Size > MaxFileBytes || total > MaxTotalBytes-file.Size ||
			err != nil || len(hash) != sha256.Size || file.SHA256 != "sha256:"+hex.EncodeToString(hash) {
			return errors.New("invalid source file path, size, order or digest")
		}
		previous, total = file.Path, total+file.Size
		found = found || file.Path == m.Dockerfile
		parts := strings.Split(file.Path, "/")
		for i := range parts {
			name := strings.Join(parts[:i+1], "/")
			key := folded(name)
			isDirectory := i < len(parts)-1
			if prior, exists := names[key]; exists && (prior != name || !directories[key] || !isDirectory) {
				return errors.New("source paths collide or conflict with a directory")
			}
			names[key], directories[key] = name, isDirectory
		}
	}
	if !found {
		return errors.New("source manifest is missing the Dockerfile")
	}
	return nil
}

func (m Manifest) Digest() (string, error) {
	if err := m.Validate(); err != nil {
		return "", err
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	return digest(raw), nil
}

func digest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}
