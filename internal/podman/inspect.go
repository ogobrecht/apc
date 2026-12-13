package podman

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"
)

const inspectionTimeout = 30 * time.Second

// Podman reports a missing pod or container with exit code 1 from its exists command.
const inspectionTargetMissingExitCode = 1

// decodeInspection decodes one inspection object and preserves the original JSON for output.
func decodeInspection(data []byte, kind string, target any) (json.RawMessage, error) {
	data = bytes.TrimSpace(data)
	if bytes.HasPrefix(data, []byte("[")) {
		var objects []json.RawMessage
		if err := json.Unmarshal(data, &objects); err != nil {
			return nil, err
		}
		if len(objects) != 1 {
			return nil, fmt.Errorf("expected one %s inspection object, got %d", kind, len(objects))
		}
		data = objects[0]
	}
	if !bytes.HasPrefix(data, []byte("{")) {
		return nil, fmt.Errorf("expected a %s inspection object", kind)
	}
	if err := json.Unmarshal(data, target); err != nil {
		return nil, err
	}
	return data, nil
}
