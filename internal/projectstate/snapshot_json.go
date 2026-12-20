package projectstate

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	stateVersion = 1
	idBytes      = 16
)

func encodeSnapshot(snapshot Snapshot) ([]byte, error) {
	if err := validateRecordKeys("ownership", snapshot.Ownership); err != nil {
		return nil, err
	}
	if err := validateRecordKeys("recovery", snapshot.Recovery); err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(struct {
		Version int `json:"version"`
		Snapshot
	}{Version: stateVersion, Snapshot: snapshot}, "", "  ")
	// RawMessage payloads can marshal individually but exceed the decoder's
	// nesting limit once embedded in the snapshot.
	if err != nil || !utf8.Valid(data) || !json.Valid(data) {
		return nil, errors.New("snapshot must contain valid JSON")
	}
	return append(data, '\n'), nil
}

func decodeSnapshot(data []byte) (Snapshot, error) {
	fields, err := decodeFields(data)
	if err != nil {
		return Snapshot{}, err
	}
	var version *big.Int
	if err := json.Unmarshal(fields["version"], &version); err != nil || version == nil {
		return Snapshot{}, errors.New("malformed state: version must be an integer")
	}
	switch version.Cmp(big.NewInt(stateVersion)) {
	case -1:
		return Snapshot{}, fmt.Errorf("unsupported state version %s (this APC supports version %d)", version, stateVersion)
	case 1:
		return Snapshot{}, fmt.Errorf("unsupported state version %s; a newer APC may be needed", version)
	}
	var snapshot Snapshot
	if err := json.Unmarshal(fields["snapshot_id"], &snapshot.ID); err != nil || !validID(snapshot.ID) {
		return Snapshot{}, errors.New("malformed state: snapshot_id must contain 32 lowercase hexadecimal digits")
	}
	for key, raw := range fields {
		var records *map[string]json.RawMessage
		switch key {
		case "version", "snapshot_id":
			continue
		case "ownership":
			records = &snapshot.Ownership
		case "recovery":
			records = &snapshot.Recovery
		default:
			return Snapshot{}, errors.New("malformed state: unexpected field")
		}
		entries, err := decodeFields(raw)
		if err != nil {
			return Snapshot{}, fmt.Errorf("%s must be an object with unique keys: %w", key, err)
		}
		*records = entries
	}
	return snapshot, nil
}

func decodeFields(data []byte) (map[string]json.RawMessage, error) {
	// Check the entire document and require an object with unique field names.
	if !utf8.Valid(data) || !json.Valid(data) || bytes.TrimSpace(data)[0] != '{' {
		return nil, errors.New("malformed state: expected a JSON object")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	_, _ = decoder.Token() // Validated opening brace.
	fields := make(map[string]json.RawMessage)
	for decoder.More() {
		start := decoder.InputOffset()
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return nil, errors.New("malformed state: invalid field name")
		}
		if strings.ContainsRune(key, utf8.RuneError) && hasUnpairedSurrogate(data[start:decoder.InputOffset()]) {
			return nil, errors.New("malformed state: field name contains an unpaired Unicode surrogate")
		}
		if _, exists := fields[key]; exists {
			return nil, errors.New("malformed state: repeated field name")
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, errors.New("malformed state: invalid field value")
		}
		fields[key] = value
	}
	return fields, nil
}

// hasUnpairedSurrogate examines the escapes in a validated JSON field name.
// encoding/json substitutes U+FFFD for unpaired surrogates, which would rename
// the record the next time we publish its snapshot.
func hasUnpairedSurrogate(raw []byte) bool {
	for {
		escape := bytes.IndexByte(raw, '\\')
		if escape < 0 {
			return false
		}
		raw = raw[escape+1:]
		if raw[0] != 'u' {
			raw = raw[1:]
			continue
		}
		code, _ := strconv.ParseUint(string(raw[1:5]), 16, 16)
		raw = raw[5:]
		switch {
		case code >= 0xDC00 && code <= 0xDFFF:
			return true
		case code >= 0xD800 && code <= 0xDBFF:
			if len(raw) < 6 || raw[0] != '\\' || raw[1] != 'u' {
				return true
			}
			low, _ := strconv.ParseUint(string(raw[2:6]), 16, 16)
			if low < 0xDC00 || low > 0xDFFF {
				return true
			}
			raw = raw[6:]
		}
	}
}

func validID(id string) bool {
	if len(id) != hex.EncodedLen(idBytes) || strings.ToLower(id) != id {
		return false
	}
	var decoded [idBytes]byte
	_, err := hex.Decode(decoded[:], []byte(id))
	return err == nil
}

func validateRecordKeys(category string, records map[string]json.RawMessage) error {
	for key := range records {
		// encoding/json substitutes invalid UTF-8 bytes, which can change or
		// collide with another record key.
		if !utf8.ValidString(key) {
			return fmt.Errorf("%s record keys must be valid UTF-8", category)
		}
	}
	return nil
}
