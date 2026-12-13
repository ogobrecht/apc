package projectstate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

const clientLaunchesKey = "client_launches"

// UpdateClientLaunches reads the account-wide launch records and any legacy
// records in the current snapshot. The callback validates and merges the
// records and returns the complete map to publish. Call under WithLifecycle.
func (l Lifecycle) UpdateClientLaunches(ctx context.Context, update func(shared, legacy map[string]json.RawMessage) ([]byte, error)) error {
	parent, dir, err := openLifecycleDir(l.home, false)
	if err != nil {
		return fmt.Errorf("open Client launch directory: %w", err)
	}
	defer parent.Close()
	defer dir.Close()

	name := l.ID + "-client-launches.json"
	check := func() error {
		if err := checkDirectoryEntry(parent, dir, lifecycleDir, nil); err != nil {
			return err
		}
		return checkLockFile(dir, l.ID+".lock", l.lock, nil)
	}
	err = WithLock(ctx, l.configDir, func(local *Locked) error {
		if err := check(); err != nil {
			return err
		}
		snapshot, err := local.Read()
		if err != nil {
			return err
		}
		if snapshot.ID != l.ID {
			return errors.New("project identity changed while checking Client launches")
		}
		var shared, legacy map[string]json.RawMessage
		baseline, err := readSnapshotFile(dir, name)
		switch {
		case err == nil:
			shared, err = decodeLaunchRecords(baseline.data)
			if err != nil {
				return err
			}
		case !errors.Is(err, ErrMissing):
			return err
		}
		raw, migrate := snapshot.Recovery[clientLaunchesKey]
		if migrate {
			legacy, err = decodeLaunchRecords(raw)
			if err != nil || len(legacy) == 0 {
				return errors.New("invalid legacy pending Client launch records")
			}
		}
		data, err := update(shared, legacy)
		if err != nil {
			return err
		}
		if err := local.Check(); err != nil {
			return err
		}
		if data != nil && (baseline == nil || !bytes.Equal(baseline.data, data)) {
			_, err := stageSnapshot(dir, data, func(staged string, source *snapshotFile) error {
				return publishStagedFile(ctx, dir, name, staged, source, baseline, check, (*os.Root).Rename)
			})
			if err != nil {
				return err
			}
		} else if err := checkSnapshotUnchanged(dir, name, baseline); err != nil {
			return err
		}
		if err := check(); err != nil {
			return err
		}
		// If publication succeeds but clearing the old snapshot fails, the
		// next call will see both copies of the same records.
		if migrate {
			delete(snapshot.Recovery, clientLaunchesKey)
			return local.Publish(snapshot.Records)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("Client launch records %q: %w", name, err)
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
