package projectstate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

const clientLaunchesFile = "client-launches.json"

// UpdateClientLaunches reads and atomically updates the pod's pending launches.
// The callback may return nil to leave the publication as-is. The caller must
// hold the lifecycle lock.
func (l Lifecycle) UpdateClientLaunches(ctx context.Context, update func(map[string]json.RawMessage) ([]byte, error)) error {
	if err := l.check(); err != nil {
		return err
	}
	baseline, err := readSnapshotFile(l.dir, clientLaunchesFile)
	var records map[string]json.RawMessage
	switch {
	case err == nil:
		records, err = decodeLaunchRecords(baseline.data)
		if err != nil {
			return fmt.Errorf("read %q: %w", clientLaunchesFile, err)
		}
	case !errors.Is(err, ErrMissing):
		return fmt.Errorf("read %q: %w", clientLaunchesFile, err)
	}
	data, err := update(records)
	if err != nil {
		return err
	}
	if data == nil || baseline != nil && bytes.Equal(baseline.data, data) {
		if err := checkSnapshotUnchanged(l.dir, clientLaunchesFile, baseline); err != nil {
			return err
		}
		return l.check()
	}
	_, err = stageSnapshot(l.dir, data, func(staged string, source *snapshotFile) error {
		return publishStagedFile(ctx, l.dir, clientLaunchesFile, staged, source, baseline, l.check, (*os.Root).Rename)
	})
	if err != nil {
		return fmt.Errorf("publish %q: %w", clientLaunchesFile, err)
	}
	return nil
}

func decodeLaunchRecords(data []byte) (map[string]json.RawMessage, error) {
	records, err := decodeFields(data)
	if err != nil {
		return nil, err
	}
	for _, raw := range records {
		fields, err := decodeFields(raw)
		if err != nil {
			return nil, err
		}
		for key := range fields {
			switch key {
			case "backend", "pod_id", "name", "client", "id":
			default:
				return nil, errors.New("invalid pending Client launch record field")
			}
		}
	}
	return records, nil
}
