package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"regexp"
	"strings"

	"github.com/semaphoreinf/platform/cmd/sema-app/term"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

// validateAtTerminal checks a spec the same way validate does and shows the result: the
// line a decode error points at, or the spec's digest. It returns the same error.
func validateAtTerminal(m term.Mode, out io.Writer, path string) error {
	data, readErr := os.ReadFile(path)
	if readErr != nil {
		return fmt.Errorf("app spec: read: %w", readErr)
	}
	var spec appspec.Spec
	resolved, err := resolveSpecEngine(data)
	if err == nil {
		if resolved.Engine != nil {
			data = resolved.Spec // a parse error points into the spec as resolved
		}
		spec, err = appspec.Parse(data)
	}
	lines := validateScreen(m, path, data, spec, err)
	if err == nil && resolved.Engine != nil {
		e := resolved.Engine.Engine
		lines = append(lines, "    "+m.Paint(term.ToneMuted, m.Text(fmt.Sprintf("engine %s · vLLM %s · CUDA %s · %s", e.Ref, e.Version, e.CUDA, e.Status))))
	}
	if _, werr := fmt.Fprintln(out, strings.Join(lines, "\n")); werr != nil {
		return werr
	}
	if err != nil {
		return shownError{err}
	}
	return nil
}

var unknownField = regexp.MustCompile(`unknown field "([^"]+)"`)

// specErrorAt finds where in data a decode error points: a byte offset from the JSON
// decoder, or the first key an unknown-field error names. -1 when it cannot tell.
func specErrorAt(data []byte, err error) int {
	var typeErr *json.UnmarshalTypeError
	var syntaxErr *json.SyntaxError
	switch {
	case errors.As(err, &typeErr) && typeErr.Offset > 0 && int(typeErr.Offset) <= len(data):
		// The offset is the end of the value: point at its start, just after the colon.
		at := bytes.LastIndexByte(data[:typeErr.Offset], ':')
		if at < 0 {
			return int(typeErr.Offset) - 1
		}
		for at++; at < len(data) && (data[at] == ' ' || data[at] == '\t'); at++ {
		}
		return at
	case errors.As(err, &syntaxErr) && syntaxErr.Offset > 0:
		return int(syntaxErr.Offset) - 1
	}
	if match := unknownField.FindStringSubmatch(err.Error()); match != nil {
		return bytes.Index(data, []byte(`"`+match[1]+`"`))
	}
	return -1
}

func validateScreen(m term.Mode, path string, data []byte, spec appspec.Spec, err error) []string {
	lines := []string{m.Header("validate", path), ""}
	if err == nil {
		digest, _ := spec.Digest()
		lines = append(lines, "  "+m.Glyph(term.GlyphDone)+" "+m.Paint(term.ToneText, "Valid ")+m.Bold(spec.Name)+"  "+
			m.Paint(term.ToneDim, m.Text(spec.Protocol+" · "+shortImage(m, spec.Image))),
			"    "+m.Paint(term.ToneMuted, "spec sha256 "+digest))
		if spec.Scaling.MinWarm == 0 {
			lines = append(lines, "  "+m.Glyph(term.GlyphWarn)+" "+m.Paint(term.ToneMuted, "scaling.min_warm is 0, so the first session waits for a cold start"))
		}
		return lines
	}
	message := specErrorMessage(err)
	at := specErrorAt(data, err)
	if at < 0 || at >= len(data) {
		return append(lines, "  "+m.Glyph(term.GlyphFail)+" "+m.Paint(term.ToneText, m.Fit(m.Text(message), term.Width-4)))
	}
	start := bytes.LastIndexByte(data[:at], '\n') + 1
	end := bytes.IndexByte(data[at:], '\n')
	if end < 0 {
		end = len(data)
	} else {
		end += at
	}
	number := bytes.Count(data[:start], []byte("\n")) + 1
	source := strings.ReplaceAll(string(data[start:end]), "\t", " ")
	column := at - start
	// The value or key under the pointer runs until a delimiter.
	width := 1
	for at+width < end && !strings.ContainsRune(",}] \n", rune(data[at+width])) {
		width++
	}
	marker := m.Paint(term.ToneDim, m.Text("│"))
	if !m.Unicode {
		marker = m.Paint(term.ToneDim, "|")
	}
	return append(lines,
		"  "+m.Glyph(term.GlyphFail)+" "+m.Bold(fmt.Sprintf("line %d", number))+"  "+m.Paint(term.ToneText, m.Fit(m.Text(message), term.Width-14)),
		"     "+marker+"  "+m.Fit(inert(m, source), term.Width-8),
		"     "+marker+"  "+strings.Repeat(" ", min(column, term.Width-10))+m.Paint(term.ToneRed, strings.Repeat("^", max(1, min(width, term.Width-10-column)))),
	)
}

// specErrorMessage says what is wrong in app.json terms: a type mismatch names the field
// and the kind of value it takes, from the decoder's own error.
func specErrorMessage(err error) string {
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) && typeErr.Field != "" && typeErr.Type != nil {
		want := "a " + typeErr.Type.Kind().String()
		switch typeErr.Type.Kind() {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
			reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
			want = "a number"
		case reflect.Bool:
			want = "true or false"
		case reflect.Slice, reflect.Array:
			want = "a list"
		case reflect.Struct, reflect.Map:
			want = "an object"
		}
		got := "a " + typeErr.Value
		if strings.HasPrefix(typeErr.Value, "a") || strings.HasPrefix(typeErr.Value, "o") {
			got = "an " + typeErr.Value
		}
		return fmt.Sprintf("%s must be %s, not %s", typeErr.Field, want, got)
	}
	return strings.TrimPrefix(strings.TrimPrefix(err.Error(), "app spec: "), "decode: ")
}
