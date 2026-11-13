// Package appstarter packages the CLI's app templates with the binary.
package appstarter

import (
	"crypto/sha256"
	"embed"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

//go:embed examples/echo.json echo/server.py starters/websocket/*
var templates embed.FS

type File struct {
	Name       string
	Data       []byte
	Executable bool
}

func WebSocket(name string) ([]File, error) {
	const template = "starters/websocket/"
	example, err := templates.ReadFile("examples/echo.json")
	if err != nil {
		return nil, err
	}
	spec, err := appspec.Parse(example)
	if err != nil {
		return nil, err
	}
	server, err := templates.ReadFile("echo/server.py")
	if err != nil {
		return nil, err
	}
	proofFile, err := templates.ReadFile(template + "image-proof.json")
	if err != nil {
		return nil, err
	}
	var proof appspec.ImageProof
	if err := json.Unmarshal(proofFile, &proof); err != nil {
		return nil, err
	}
	repository, _, _ := strings.Cut(spec.Image, "@")
	spec.Name = name
	spec.Image = fmt.Sprintf("%s@sha256:%x", repository, sha256.Sum256(proof.Root))
	spec.Command = []string{"python", "-u", "-c", string(server)}
	spec.Scaling.MaxReplicas = 1
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	if _, err := proof.Resolve(spec.Image); err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		return nil, err
	}
	files := []File{
		{Name: "app.json", Data: append(data, '\n')},
		{Name: "server.py", Data: server},
		{Name: "image-proof.json", Data: proofFile},
	}
	for _, name := range []string{".dockerignore", "Dockerfile", "README.md", "client.sh", "fixture.json"} {
		data, err := templates.ReadFile(template + name)
		if err != nil {
			return nil, err
		}
		if name == "Dockerfile" {
			data = []byte(strings.ReplaceAll(string(data), "{{IMAGE}}", spec.Image))
		}
		files = append(files, File{Name: name, Data: data, Executable: name == "client.sh"})
	}
	return files, nil
}
