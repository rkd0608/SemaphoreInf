package engines

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// SpecField is the app.json key naming a catalog engine.
const SpecField = "engine"

// SpecEngine returns the engine app.json names, "" when it names none.
func SpecEngine(raw []byte) (string, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return "", nil // not an object: the spec parser reports it
	}
	value, ok := fields[SpecField]
	if !ok {
		return "", nil
	}
	var ref string
	if err := json.Unmarshal(value, &ref); err != nil || ref == "" {
		return "", errors.New(`app spec: engine must be a catalog name such as "vllm@0.35-cu13"`)
	}
	return ref, nil
}

// ResolvedSpec is app.json with its engine replaced by the engine's pinned image.
type ResolvedSpec struct {
	// Spec is the app spec the API receives: no engine field, the engine's image.
	Spec []byte
	// Proof is the engine image's verified registry documents, sent as the image proof.
	Proof []byte
	// Engine is the resolved entry; nil when app.json names no engine.
	Engine *Resolved
}

// ResolveSpec resolves app.json's engine on the client, before anything is uploaded, so the API
// sees an ordinary digest-pinned spec and its proof: older servers need no change, and the
// server's CUDA preflight and routing see the real image. A spec that names no engine is
// returned unchanged. A spec that names both an engine and a different image is refused.
func (c Catalog) ResolveSpec(raw []byte) (ResolvedSpec, error) {
	ref, err := SpecEngine(raw)
	if err != nil || ref == "" {
		return ResolvedSpec{Spec: raw}, err
	}
	resolved, err := c.Resolve(ref)
	if err != nil {
		return ResolvedSpec{}, fmt.Errorf("app spec: engine: %w", err)
	}
	var fields map[string]json.RawMessage
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&fields); err != nil {
		return ResolvedSpec{}, fmt.Errorf("app spec: decode: %w", err)
	}
	if existing, ok := fields["image"]; ok {
		var image string
		if json.Unmarshal(existing, &image) != nil || (image != "" && image != resolved.Image) {
			return ResolvedSpec{}, fmt.Errorf("app spec: engine %s runs %s; remove image, or remove engine to run your own image", ref, resolved.Image)
		}
	}
	if raw, ok := fields["gpu"]; ok {
		var gpu struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(raw, &gpu) == nil && gpu.Type != "" && !slices.Contains(resolved.Engine.GPUTypes, gpu.Type) {
			return ResolvedSpec{}, fmt.Errorf("app spec: engine %s is tested on %s, not %s", ref, strings.Join(resolved.Engine.GPUTypes, ", "), gpu.Type)
		}
	}
	delete(fields, SpecField)
	image, err := json.Marshal(resolved.Image)
	if err != nil {
		return ResolvedSpec{}, err
	}
	fields["image"] = image
	spec, err := json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return ResolvedSpec{}, err
	}
	proof, err := files.ReadFile(resolved.Engine.Proof)
	if err != nil {
		return ResolvedSpec{}, err
	}
	return ResolvedSpec{Spec: append(spec, '\n'), Proof: proof, Engine: &resolved}, nil
}

// WithEngine puts the engine field back into a spec the CLI re-wrote (for example after pinning
// weights), first after the opening brace, keeping the rest of the file as written.
func WithEngine(spec []byte, ref string) ([]byte, error) {
	if ref == "" {
		return spec, nil
	}
	trimmed := bytes.TrimLeft(spec, " \t\r\n")
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, errors.New("app spec: object required")
	}
	name, err := json.Marshal(ref)
	if err != nil {
		return nil, err
	}
	rest := bytes.TrimLeft(trimmed[1:], " \t\r\n")
	separator := ","
	if len(rest) > 0 && rest[0] == '}' {
		separator = ""
	}
	out := append([]byte("{\n  \""+SpecField+"\": "), name...)
	out = append(out, separator+"\n  "...)
	return append(out, rest...), nil
}
