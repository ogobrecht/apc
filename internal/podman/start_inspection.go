package podman

import (
	"encoding/json"
	"errors"
	"fmt"
)

// PortBinding is an effective published address and port reported by Podman.
type PortBinding struct {
	HostIP   *string `json:"HostIp"`
	HostPort string  `json:"HostPort"`
}

// PublishedPorts reads the pod's effective mappings. A missing field cannot
// establish that the pod has no mappings.
func (pod PodInspection) PublishedPorts() (map[string][]PortBinding, error) {
	var observation struct {
		InfraConfig struct {
			PortBindings map[string][]PortBinding
		}
	}
	err := json.Unmarshal(pod.JSON, &observation)
	if err != nil || observation.InfraConfig.PortBindings == nil {
		return nil, errors.New("could not verify pod ports from Podman inspection")
	}
	return observation.InfraConfig.PortBindings, nil
}

// StartSettings contains observations needed for drift and state preflight.
type StartSettings struct {
	ImageID   string `json:"Image"`
	ImageName string
	State     struct {
		Status string
	}
	Config struct {
		CreateCommand []string
		Command       json.RawMessage `json:"Cmd"`
		Environment   *[]string       `json:"Env"`
	}
	Mounts []ContainerMount
}

// ContainerMount holds the effective mount settings used for lifecycle checks.
type ContainerMount struct {
	Type        string
	Name        string
	Source      string
	Destination string
	Mode        string
	Options     []string
	RW          *bool
	Propagation string
}

// StartSettings reads the additional fields required for startup without
// imposing those fields on read-only inspection or log commands.
func (container ContainerInspection) StartSettings() (StartSettings, error) {
	var settings StartSettings
	if err := json.Unmarshal(container.JSON, &settings); err != nil {
		var field *json.UnmarshalTypeError
		if errors.As(err, &field) {
			return StartSettings{}, fmt.Errorf("could not verify service setting %s from Podman inspection", field.Field)
		}
		return StartSettings{}, errors.New("could not verify service settings from Podman inspection")
	}
	return settings, nil
}
