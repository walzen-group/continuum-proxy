package v1

import (
	"embed"
	"encoding/json"
	"fmt"
)

//go:embed testdata/*.json
var exampleFS embed.FS

// LoadExamples returns a fresh copy of each JSON exchange keyed by filename
// (for example, "hello.json"). Callers need no checkout of this module.
func LoadExamples() (map[string]json.RawMessage, error) {
	entries, err := exampleFS.ReadDir("testdata")
	if err != nil {
		return nil, err
	}
	examples := make(map[string]json.RawMessage, len(entries))
	for _, entry := range entries {
		data, err := exampleFS.ReadFile("testdata/" + entry.Name())
		if err != nil {
			return nil, err
		}
		if !json.Valid(data) {
			return nil, fmt.Errorf("invalid JSON in %s", entry.Name())
		}
		examples[entry.Name()] = data
	}
	return examples, nil
}
