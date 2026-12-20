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

// StartSettings contains observations needed for configuration drift checks.
type StartSettings struct {
	ImageID string `json:"Image"`
	Config  struct {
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

// StartSettings reads additional startup observations independently and returns
// usable observations alongside any decoding errors.
func (container ContainerInspection) StartSettings() (StartSettings, error) {
	var raw struct {
		Image  json.RawMessage
		Config json.RawMessage
		Mounts json.RawMessage
	}
	if err := json.Unmarshal(container.JSON, &raw); err != nil {
		return StartSettings{}, errors.New("could not verify service settings from Podman inspection")
	}

	var settings StartSettings
	mounts, mountErr := readStartMounts(raw.Mounts)
	settings.Mounts = mounts
	err := errors.Join(readStartSetting(raw.Image, "Image", &settings.ImageID), mountErr)
	var cfg struct {
		CreateCommand json.RawMessage
		Cmd           json.RawMessage
		Env           json.RawMessage
	}
	if configErr := readStartSetting(raw.Config, "Config", &cfg); configErr != nil {
		return settings, errors.Join(err, configErr)
	}
	settings.Config.Command = cfg.Cmd
	return settings, errors.Join(
		err,
		readStartSetting(cfg.CreateCommand, "Config.CreateCommand", &settings.Config.CreateCommand),
		readStartSetting(cfg.Env, "Config.Env", &settings.Config.Environment),
	)
}

func readStartMounts(raw json.RawMessage) ([]ContainerMount, error) {
	var entries []json.RawMessage
	if err := readStartSetting(raw, "Mounts", &entries); err != nil || entries == nil {
		return nil, err
	}
	mounts := make([]ContainerMount, len(entries))
	var findings []error
	for i, entry := range entries {
		// Unmarshal retains valid fields on a type error. Read RW separately
		// so a malformed value cannot become a pointer to false.
		observation := struct {
			*ContainerMount
			RW json.RawMessage
		}{ContainerMount: &mounts[i]}
		field := fmt.Sprintf("Mounts[%d]", i)
		if err := json.Unmarshal(entry, &observation); err != nil {
			findings = append(findings, fmt.Errorf("could not verify service setting %s from Podman inspection", field))
		}
		if err := readStartSetting(observation.RW, field+".RW", &mounts[i].RW); err != nil {
			findings = append(findings, err)
		}
	}
	return mounts, errors.Join(findings...)
}

func readStartSetting[T any](raw json.RawMessage, field string, dst *T) error {
	if len(raw) != 0 {
		var value T
		if err := json.Unmarshal(raw, &value); err != nil {
			return fmt.Errorf("could not verify service setting %s from Podman inspection", field)
		}
		*dst = value
	}
	return nil
}
